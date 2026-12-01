package core

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"helico/internal/agenthistory"
	"helico/internal/agents/claude"
)

var (
	claudeHistoryName        = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\.jsonl$`)
	claudeHistoryCommand     = regexp.MustCompile(`<command-name>/?([^<]*)</command-name>`)
	claudeHistoryCommandArgs = regexp.MustCompile(`(?s)<command-args>(.*?)</command-args>`)
	claudeHistoryHandBack    = regexp.MustCompile(`(?s)^\[Subagent hand-back\].*?The report follows:\n`)
	claudeHistoryIndent      = regexp.MustCompile(`(?m)^ {2}`)
)

type claudeHistoryLine struct {
	Type, UUID, ParentUUID, LogicalParentUUID, Subtype, CWD, CustomTitle, AITitle, Summary string
	IsSidechain, IsMeta, IsCompactSummary                                                  bool
	Timestamp, ToolUseResult                                                               json.RawMessage
	Message                                                                                struct{ Content json.RawMessage }
}

func (line claudeHistoryLine) prompt() string {
	if line.Type != "user" || line.IsMeta || line.IsCompactSummary || line.IsSidechain {
		return ""
	}
	var text string
	if json.Unmarshal(line.Message.Content, &text) != nil {
		var blocks []claude.Block
		_ = json.Unmarshal(line.Message.Content, &blocks)
		var parts []string
		for _, block := range blocks {
			switch block.Type {
			case "tool_result":
				return ""
			case "image":
				parts = append(parts, "[图片]")
			case "text":
				if block.Text != "" {
					parts = append(parts, block.Text)
				}
			}
		}
		text = strings.Join(parts, "\n")
	}
	if command := claudeHistoryCommand.FindStringSubmatch(text); len(command) > 1 {
		name := "/" + strings.TrimSpace(command[1])
		if args := claudeHistoryCommandArgs.FindStringSubmatch(text); len(args) > 1 {
			name += " " + strings.TrimSpace(args[1])
		}
		return strings.TrimSpace(name)
	}
	text = strings.TrimSpace(text)
	head := strings.ToLower(text)
	for _, prefix := range []string{"<local-command-", "<system-reminder>", "<task-notification>", "<bash-input>", "<bash-stdout>",
		"<bash-stderr>", "<user-prompt-submit-hook>", "<command-message>", "caveat: the messages below were generated", "[request interrupted"} {
		if strings.HasPrefix(head, prefix) {
			return ""
		}
	}
	return text
}

func readClaudeTranscript(ctx context.Context, file string, summary bool) ([]claudeHistoryLine, error) {
	var lines []claudeHistoryLine
	err := scanTranscript(ctx, file, summary, func(raw []byte) bool {
		var line claudeHistoryLine
		if json.Unmarshal(raw, &line) == nil && line.Type != "" {
			lines = append(lines, line)
		}
		return true
	})
	return lines, err
}

func summarizeClaudeHistory(path string, lines []claudeHistoryLine, modified int64) nativeSession {
	var cwd, prompt, custom, ai, automatic string
	var start int64
	for _, line := range lines {
		switch line.Type {
		case "custom-title":
			if title := strings.TrimSpace(line.CustomTitle); title != "" {
				custom = title
			}
		case "ai-title":
			if title := strings.TrimSpace(line.AITitle); title != "" {
				ai = title
			}
		case "summary":
			if automatic == "" {
				automatic = strings.TrimSpace(line.Summary)
			}
		}
		if line.IsSidechain {
			continue
		}
		if cwd == "" {
			cwd = line.CWD
		}
		if start == 0 {
			start = agenthistory.ParseTime(line.Timestamp, 0)
		}
		if prompt == "" {
			prompt = line.prompt()
		}
	}
	if cwd == "" || prompt == "" {
		return nativeSession{}
	}
	title := custom
	if title == "" {
		title = ai
	}
	if title == "" {
		title = automatic
	}
	if title == "" {
		title = transcriptTitle(prompt, 80)
	}
	if start == 0 {
		start = modified
	}
	id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	return nativeSession{path: path, resumeID: id, named: custom != "", externalSession: externalSession{
		Agent: "claude", SessionID: id, CWD: cwd, Title: title, FirstPrompt: transcriptTitle(prompt, 200),
		StartedAt: start, UpdatedAt: modified, Continuation: "native",
	}}
}

type claudeHistoryResult struct {
	block claude.Block
	raw   json.RawMessage
}

func (s *Server) projectClaudeHistory(ctx context.Context, source nativeSession, lines []claudeHistoryLine) importTranscript {
	byID := map[string]claudeHistoryLine{}
	results := map[string]claudeHistoryResult{}
	var leaf string
	for _, line := range lines {
		if line.IsSidechain {
			continue
		}
		if line.UUID != "" {
			byID[line.UUID] = line
			if line.Type == "user" || line.Type == "assistant" {
				leaf = line.UUID
			}
		}
		if line.Type == "user" {
			var blocks []claude.Block
			_ = json.Unmarshal(line.Message.Content, &blocks)
			for _, block := range blocks {
				if block.Type == "tool_result" && block.ToolUseID != "" {
					results[block.ToolUseID] = claudeHistoryResult{block, line.ToolUseResult}
				}
			}
		}
	}
	kept := map[string]bool{}
	for leaf != "" && !kept[leaf] {
		line, found := byID[leaf]
		if !found {
			break
		}
		kept[leaf] = true
		leaf = line.ParentUUID
		if leaf == "" {
			leaf = line.LogicalParentUUID
		}
	}
	b := transcriptBuilder{positions: map[string]int{}}
	var firstAt int64
	var status, last string
	closeTurn := func() {
		if b.ref == "" {
			return
		}
		if len(b.replies) != 0 {
			b.message("assistant", b.replies[len(b.replies)-1], b.lastAt)
		}
		b.put("turn:"+b.ref, b.lastAt, chatItem{"kind": "turn", "state": status, "error": nil,
			"durationMs": b.lastAt - firstAt, "usage": nil, "providerRef": optionalText(last)})
		b.ref, b.replies = "", nil
	}
	for _, line := range lines {
		if !kept[line.UUID] || line.IsSidechain {
			continue
		}
		at := agenthistory.ParseTime(line.Timestamp, source.StartedAt)
		switch line.Type {
		case "system":
			if line.Subtype == "compact_boundary" {
				b.put("n:"+line.UUID, at, chatItem{"kind": "notice", "level": "info", "text": "对话上下文已压缩"})
			}
		case "user":
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(claudeHistoryText(line.Message.Content, false))), "[request interrupted") {
				status = "interrupted"
			}
			if prompt := line.prompt(); prompt != "" {
				closeTurn()
				images := s.importImages(ctx, &b, line.Message.Content, source.CWD, at)
				b.user(line.UUID, prompt, at, images)
				firstAt, status, last = at, "completed", ""
			}
		case "assistant":
			var blocks []claude.Block
			if json.Unmarshal(line.Message.Content, &blocks) != nil {
				continue
			}
			for index, block := range blocks {
				id := "c:" + line.UUID + ":" + strconv.Itoa(index)
				switch block.Type {
				case "text":
					if strings.TrimSpace(block.Text) != "" {
						b.put(id, at, chatItem{"kind": "assistant", "text": block.Text, "streaming": false})
						b.replies = append(b.replies, block.Text)
					}
				case "thinking":
					if strings.TrimSpace(block.Thinking) != "" {
						b.put(id, at, chatItem{"kind": "reasoning", "text": block.Thinking, "streaming": false})
					}
				case "tool_use", "server_tool_use":
					s.projectClaudeHistoryTool(ctx, &b, source, block, results[block.ID], at)
				}
			}
			b.lastAt, last = max(b.lastAt, at), line.UUID
		}
	}
	closeTurn()
	return b.transcript
}

func claudeHistoryText(raw json.RawMessage, imagePlaceholder bool) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var content []claude.Block
	_ = json.Unmarshal(raw, &content)
	var parts []string
	for _, block := range content {
		if block.Type == "image" && imagePlaceholder {
			parts = append(parts, "[图片]")
		} else if block.Text != "" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func (s *Server) projectClaudeHistoryTool(ctx context.Context, b *transcriptBuilder, source nativeSession, block claude.Block, result claudeHistoryResult, at int64) {
	if block.ID == "" || slices.Contains([]string{"AskUserQuestion", "ToolSearch", "TaskCreate", "TaskUpdate", "TaskList", "TaskGet", "TodoWrite"}, block.Name) {
		return
	}
	if block.Name == "" {
		block.Name = "tool"
	}
	item := claudeHistoryTool(block.Name, block.Input)
	diffs := item["diffs"].([]chatDiff)
	if result.block.ToolUseID != "" {
		images := s.importImages(ctx, b, result.block.Content, source.CWD, at)
		output := claudeHistoryText(result.block.Content, len(images) == 0)
		output = claudeHistoryIndent.ReplaceAllString(claudeHistoryHandBack.ReplaceAllString(output, ""), "")
		item["output"] = optionalText(clipClaudeText(output, 20_000))
		if len(images) > 0 {
			item["images"] = images
		}
		if result.block.Error {
			item["status"] = "failed"
		} else {
			item["status"], item["diffs"] = "done", claudeResultDiffs(diffs, result.raw)
			if block.Name == "Bash" {
				item["execution"] = map[string]any{"status": "completed", "exitCode": nil}
			}
		}
	}
	b.put("t:"+block.ID, at, item)
}

func claudeHistoryTool(name string, raw json.RawMessage) chatItem {
	var params map[string]json.RawMessage
	_ = json.Unmarshal(raw, &params)
	title := claudeToolTitle(name, params)
	var input, description *string
	switch name {
	case "Bash", "Monitor":
		input = optionalText(claudeField(params, "command"))
		description = optionalText(strings.TrimSpace(claudeField(params, "description")))
	case "ExitPlanMode":
		input = optionalText(claudeField(params, "plan"))
	case "Read", "Write", "Edit", "MultiEdit", "Glob", "Grep", "WebFetch", "WebSearch":
	default:
		var formatted bytes.Buffer
		if len(params) > 0 && json.Indent(&formatted, raw, "", "  ") == nil {
			input = optionalText(clipClaudeText(formatted.String(), 4000))
		}
	}
	switch name {
	case "Glob", "Grep":
		var terms []string
		for _, key := range []string{"pattern", "path"} {
			if term := claudeField(params, key); term != "" {
				terms = append(terms, term)
			}
		}
		title = strings.Join(terms, " · ")
	case "NotebookEdit":
		title = claudeField(params, "notebook_path")
	}
	return chatItem{"kind": "tool", "name": name, "title": title, "description": description,
		"input": input, "status": "interrupted", "output": nil, "diffs": claudeInputDiffs(name, params)}
}
