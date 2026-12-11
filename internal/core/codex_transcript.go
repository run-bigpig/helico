package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"helico/internal/agenthistory"
	"helico/internal/agents/codex"
	"helico/internal/protocol"
	"helico/internal/store"
)

type codexHistoryLine struct {
	Type      string
	Timestamp json.RawMessage
	Payload   json.RawMessage
}

type codexHistoryMeta struct {
	ID, CWD, Originator string
	Timestamp           json.RawMessage
	Source              json.RawMessage
	ThreadSource        string `json:"thread_source"`
}

type codexHistoryEvent struct {
	Type   string
	TurnID string `json:"turn_id"`
	Reply  string `json:"last_agent_message"`
	Item   codexHistoryItem
}

type codexHistoryItem struct {
	Type, ID, Role, Text, Status, Server, Tool, Kind, Query, Path, RevisedPrompt, SavedPath string
	Content, Command, Arguments, Error, Failure                                             json.RawMessage
	Summary                                                                                 []string `json:"summary_text"`
	AggregatedOutput                                                                        *string  `json:"aggregated_output"`
	Stdout                                                                                  *string
	ExitCode                                                                                *int                                       `json:"exit_code"`
	Actions                                                                                 []struct{ Type, Name, Path, Query string } `json:"parsed_cmd"`
	Changes                                                                                 map[string]struct {
		Type, Content string
		UnifiedDiff   *string `json:"unified_diff"`
	}
	Result struct{ Content json.RawMessage }
}

func codexHistoryText(raw json.RawMessage) string {
	var blocks []struct{ Type, Text string }
	_ = json.Unmarshal(raw, &blocks)
	texts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		if block.Text != "" {
			texts = append(texts, block.Text)
		} else if slices.Contains([]string{"image", "local_image", "input_image"}, block.Type) {
			texts = append(texts, "[图片]")
		}
	}
	return strings.TrimSpace(strings.Join(texts, "\n"))
}

func codexHistoryPrompt(item codexHistoryItem) string {
	text := codexHistoryText(item.Content)
	if item.Type == "UserMessage" {
		return text
	}
	if item.Type != "message" || item.Role != "user" {
		return ""
	}
	for _, prefix := range []string{"<", "# AGENTS.md", "# Context from my IDE setup", "# In app browser:", "# Browser comments:",
		"# Files mentioned by the user:", "# Diff comments:", "# Selected text:", "# Review findings:", "You are Codex"} {
		if strings.HasPrefix(text, prefix) {
			return ""
		}
	}
	return text
}

func readCodexTranscript(ctx context.Context, path string, summary bool) (codexHistoryMeta, []codexHistoryLine, error) {
	var meta codexHistoryMeta
	var lines []codexHistoryLine
	first := true
	err := scanTranscript(ctx, path, summary, func(raw []byte) bool {
		var line codexHistoryLine
		if first {
			first = false
			var source string
			if json.Unmarshal(raw, &line) != nil || line.Type != "session_meta" ||
				json.Unmarshal(line.Payload, &meta) != nil || json.Unmarshal(meta.Source, &source) != nil || source == "" ||
				meta.ThreadSource != "" && meta.ThreadSource != "user" || meta.Originator == "helico" {
				meta = codexHistoryMeta{}
				return false
			}
			return true
		}
		if json.Unmarshal(raw, &line) != nil {
			return true
		}
		lines = append(lines, line)
		return !summary || codexLinePrompt(line) == ""
	})
	return meta, lines, err
}

func codexLinePrompt(line codexHistoryLine) string {
	if line.Type == "event_msg" {
		var event codexHistoryEvent
		if json.Unmarshal(line.Payload, &event) == nil && event.Type == "item_completed" && event.Item.Type == "UserMessage" {
			return codexHistoryPrompt(event.Item)
		}
	}
	if line.Type == "response_item" {
		var item codexHistoryItem
		if json.Unmarshal(line.Payload, &item) == nil {
			return codexHistoryPrompt(item)
		}
	}
	return ""
}

func summarizeCodexHistory(path string, meta codexHistoryMeta, lines []codexHistoryLine, name string, modified int64) nativeSession {
	var prompt string
	for _, line := range lines {
		if prompt = codexLinePrompt(line); prompt != "" {
			break
		}
	}
	if prompt == "" {
		prompt = name
	}
	if prompt == "" {
		return nativeSession{}
	}
	if name == "" {
		name = transcriptTitle(prompt, 80)
	}
	return nativeSession{path: path, resumeID: meta.ID, externalSession: externalSession{
		Agent: "codex", SessionID: meta.ID, CWD: meta.CWD, Title: name, FirstPrompt: transcriptTitle(prompt, 200),
		StartedAt: agenthistory.ParseTime(meta.Timestamp, modified), UpdatedAt: modified, Continuation: "native",
	}}
}

func codexThreadTitles(ctx context.Context, home string) (map[string]string, error) {
	titles := map[string]string{}
	err := scanTranscript(ctx, filepath.Join(home, "session_index.jsonl"), false, func(raw []byte) bool {
		var entry struct {
			ID   string
			Name string `json:"thread_name"`
		}
		if json.Unmarshal(raw, &entry) == nil && strings.TrimSpace(entry.Name) != "" {
			titles[entry.ID] = strings.TrimSpace(entry.Name)
		}
		return true
	})
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return titles, err
}

func codexArchivedThreads(ctx context.Context, home string) (map[string]bool, error) {
	entries, err := os.ReadDir(home)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var latest string
	version := -1
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasPrefix(name, "state_") || !strings.HasSuffix(name, ".sqlite") {
			continue
		}
		if number, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(name, "state_"), ".sqlite")); err == nil && number > version {
			version, latest = number, name
		}
	}
	if latest == "" {
		return nil, nil
	}
	db, err := agenthistory.OpenDatabase(filepath.Join(home, latest))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var hasArchive bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('threads') WHERE name = 'archived')").Scan(&hasArchive); err != nil || !hasArchive {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, "SELECT id FROM threads WHERE archived = 1")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	archived := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		archived[id] = true
	}
	return archived, rows.Err()
}

func (s *Server) projectCodexHistory(ctx context.Context, source nativeSession, lines []codexHistoryLine) importTranscript {
	type turn struct {
		id, ref, reply, state string
		started, ended        int64
		reported              bool
	}
	type record struct {
		turn  *turn
		event codexHistoryEvent
	}
	records := make([]record, len(lines))
	var turns []*turn
	byID := map[string]*turn{}
	var current *turn
	for index, line := range lines {
		var event codexHistoryEvent
		if line.Type == "event_msg" && json.Unmarshal(line.Payload, &event) == nil && event.TurnID != "" {
			if byID[event.TurnID] == nil {
				at := agenthistory.ParseTime(line.Timestamp, source.StartedAt)
				byID[event.TurnID] = &turn{id: event.TurnID, started: at, state: "interrupted"}
				turns = append(turns, byID[event.TurnID])
			}
			current = byID[event.TurnID]
			current.ended = max(current.ended, agenthistory.ParseTime(line.Timestamp, source.StartedAt))
			current.reported = current.reported || event.Type == "item_completed"
		}
		records[index] = record{turn: current, event: event}
	}
	b := transcriptBuilder{positions: map[string]int{}}
	fallback := 0
	var legacy *turn
	for index, line := range lines {
		at := agenthistory.ParseTime(line.Timestamp, source.StartedAt)
		record := records[index]
		switch line.Type {
		case "response_item":
			var item codexHistoryItem
			if json.Unmarshal(line.Payload, &item) != nil || item.Type != "message" {
				continue
			}
			fallback++
			if record.turn != nil && record.turn.reported {
				continue
			}
			id := "m" + strconv.Itoa(fallback)
			if prompt := codexHistoryPrompt(item); prompt != "" {
				legacy = &turn{ref: id, started: at, ended: at, state: "completed"}
				turns = append(turns, legacy)
				s.putCodexHistoryUser(ctx, &b, id, prompt, item.Content, source.CWD, at)
			} else if item.Role == "assistant" {
				if text := codexHistoryText(item.Content); text != "" {
					b.put("m:"+id, at, chatItem{"kind": "assistant", "text": text, "streaming": false})
					if legacy != nil {
						legacy.reply, legacy.ended = text, at
					}
				}
			}
		case "event_msg":
			turn, event := record.turn, record.event
			if turn == nil || event.TurnID == "" || !turn.reported {
				continue
			}
			switch event.Type {
			case "task_complete":
				turn.state = "completed"
				if strings.TrimSpace(event.Reply) != "" {
					turn.reply = event.Reply
				}
			case "turn_aborted":
				turn.state = "interrupted"
			case "item_completed":
				item := event.Item
				if item.ID == "" {
					continue
				}
				id := turn.id + ":" + item.ID
				if item.Type == "UserMessage" {
					if prompt := codexHistoryPrompt(item); prompt != "" {
						if turn.ref == "" {
							turn.ref = id
						}
						s.putCodexHistoryUser(ctx, &b, id, prompt, item.Content, source.CWD, at)
					}
				} else if reply := projectCodexHistoryItem(&b, id, item, at); reply != "" {
					turn.reply = reply
				}
			}
		}
	}
	for _, turn := range turns {
		if turn.ref == "" && !turn.reported {
			continue
		}
		id := turn.id
		if id == "" {
			id = turn.ref
		}
		b.ref = turn.ref
		if turn.ref != "" && turn.reply != "" {
			b.message("assistant", turn.reply, turn.ended)
		}
		if turn.reported {
			b.put("turn:"+id, turn.ended, chatItem{"kind": "turn", "state": turn.state, "error": nil,
				"durationMs": turn.ended - turn.started, "usage": nil, "providerRef": turn.id})
		}
	}
	slices.SortStableFunc(b.transcript.items, func(a, b chatItem) int {
		return cmp.Compare(importNumber(a["at"]), importNumber(b["at"]))
	})
	slices.SortStableFunc(b.transcript.messages, func(a, b store.ChatMessage) int {
		return cmp.Compare(a.CreatedAt, b.CreatedAt)
	})
	return b.transcript
}

func (s *Server) putCodexHistoryUser(ctx context.Context, b *transcriptBuilder, id, prompt string, content json.RawMessage, cwd string, at int64) {
	images := s.importImages(ctx, b, content, cwd, at)
	if len(images) == 0 {
		images = []chatImage{}
	}
	b.ref = id
	b.put("u:"+id, at, chatItem{"kind": "user", "text": prompt, "images": images})
	b.message("user", prompt, at)
}

func codexMCPTool(server, name string, arguments, content json.RawMessage, status string) chatItem {
	tool := chatItem{"kind": "tool", "status": status, "input": nil, "diffs": []chatDiff{}}
	if server == "" {
		server = "mcp"
	}
	if name == "" {
		name = "tool"
	}
	tool["name"], tool["title"] = server+"."+name, ""
	tool["display"] = map[string]string{"server": server, "name": name}
	var args map[string]json.RawMessage
	if json.Unmarshal(arguments, &args) == nil && len(args) != 0 {
		var formatted bytes.Buffer
		if json.Indent(&formatted, arguments, "", "  ") == nil {
			tool["input"] = protocol.ClipText(formatted.String(), 4000)
		}
		decoder := json.NewDecoder(bytes.NewReader(arguments))
		_, _ = decoder.Token()
		for decoder.More() {
			_, err := decoder.Token()
			if err != nil {
				break
			}
			var value json.RawMessage
			if decoder.Decode(&value) != nil {
				break
			}
			var text string
			if json.Unmarshal(value, &text) == nil && string(value) != "null" {
				title, _, _ := strings.Cut(text, "\n")
				tool["title"] = protocol.ClipText(title, 500)
				break
			}
		}
	}
	tool["output"] = optionalText(protocol.ClipText(codexHistoryText(content), 20_000))
	return tool
}

func projectCodexHistoryItem(b *transcriptBuilder, id string, item codexHistoryItem, at int64) string {
	status := "done"
	switch {
	case item.Status == "declined":
		status = "denied"
	case item.Status == "failed" || len(item.Error) > 0 && string(item.Error) != "null":
		status = "failed"
	case item.Status == "in_progress" || item.Status == "inProgress":
		status = "interrupted"
	case item.ExitCode != nil && *item.ExitCode != 0:
		status = "failed"
	}
	tool := chatItem{"kind": "tool", "status": status, "input": nil, "output": nil, "diffs": []chatDiff{}}
	switch item.Type {
	case "AgentMessage", "Plan":
		reply := item.Text
		if item.Type == "AgentMessage" {
			reply = codexHistoryText(item.Content)
		}
		if strings.TrimSpace(reply) != "" {
			b.put("m:"+id, at, chatItem{"kind": "assistant", "text": reply, "streaming": false})
			return reply
		}
		return ""
	case "Reasoning":
		if text := strings.Join(item.Summary, "\n"); strings.TrimSpace(text) != "" {
			b.put("r:"+id, at, chatItem{"kind": "reasoning", "text": text, "streaming": false})
		}
		return ""
	case "CommandExecution":
		command := codexHistoryCommand(item.Command)
		tool["name"], tool["title"], tool["input"] = "commandExecution", command, command
		tool["description"] = item.commandDescription()
		output := item.AggregatedOutput
		if output == nil {
			output = item.Stdout
		}
		tool["output"] = optionalText(protocol.ClipText(derefText(output), 20_000))
		if status == "done" || status == "failed" {
			execution := "completed"
			if status == "failed" {
				execution = "failed"
			}
			tool["execution"] = map[string]any{"status": execution, "exitCode": item.ExitCode}
		}
	case "FileChange":
		paths := make([]string, 0, len(item.Changes))
		for path := range item.Changes {
			paths = append(paths, path)
		}
		slices.Sort(paths)
		diffs := make([]chatDiff, 0, len(paths))
		for _, path := range paths {
			entry := item.Changes[path]
			change := codex.FileChange{Path: path, Diff: entry.Content}
			change.Kind.Type = entry.Type
			if entry.UnifiedDiff != nil {
				change.Diff = *entry.UnifiedDiff
			}
			diffs = append(diffs, codexDiff(change))
		}
		tool["name"], tool["title"], tool["diffs"] = "fileChange", strings.Join(paths, ", "), diffs
	case "McpToolCall":
		tool = codexMCPTool(item.Server, item.Tool, item.Arguments, item.Result.Content, status)
	case "Extension", "WebSearch":
		switch {
		case item.Kind == "image_gen.generation":
			var failure string
			if json.Unmarshal(item.Failure, &failure) != nil {
				var detail struct{ Message string }
				_ = json.Unmarshal(item.Failure, &detail)
				failure = detail.Message
			}
			if failure != "" {
				tool["status"] = "failed"
			}
			tool["name"], tool["title"], tool["output"] = "imageGeneration", item.SavedPath, optionalText(failure)
			tool["input"] = optionalText(protocol.ClipText(item.RevisedPrompt, 4000))
		case item.Query != "":
			tool["name"], tool["title"], tool["status"] = "webSearch", item.Query, "done"
		default:
			return ""
		}
	case "ImageView":
		if item.Path == "" {
			return ""
		}
		tool["name"], tool["title"], tool["status"] = "imageView", strings.TrimPrefix(item.Path, "file://"), "done"
	case "ContextCompaction":
		b.put("n:"+id, at, chatItem{"kind": "notice", "level": "info", "text": "对话上下文已压缩"})
		return ""
	default:
		return ""
	}
	b.put("t:"+id, at, tool)
	return ""
}

func codexHistoryCommand(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return codex.DisplayCommand(text)
	}
	var args []string
	_ = json.Unmarshal(raw, &args)
	if len(args) == 3 && (args[1] == "-lc" || args[1] == "-c") &&
		slices.Contains([]string{"sh", "bash", "zsh", "dash", "ksh"}, filepath.Base(args[0])) {
		return args[2]
	}
	return strings.Join(args, " ")
}

func (item codexHistoryItem) commandDescription() *string {
	var descriptions, reads []string
	flush := func() {
		if len(reads) > 0 {
			descriptions = append(descriptions, "读取 "+strings.Join(reads, "、"))
			reads = nil
		}
	}
	for _, action := range item.Actions {
		if action.Type == "read" && action.Name != "" {
			reads = append(reads, action.Name)
			continue
		}
		flush()
		switch {
		case action.Type == "list_files" && action.Path != "":
			descriptions = append(descriptions, "列出 "+action.Path+" 里的文件")
		case action.Type == "search" && action.Query != "":
			description := "搜索「" + action.Query + "」"
			if action.Path != "" {
				description += "（" + action.Path + "）"
			}
			descriptions = append(descriptions, description)
		default:
			return nil
		}
	}
	flush()
	return optionalText(strings.Join(descriptions, "，"))
}
