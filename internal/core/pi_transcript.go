package core

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"helico/internal/agenthistory"
	"helico/internal/attachments"
	"helico/internal/protocol"
)

type piHistoryEntry struct {
	Type, ID, ParentID, CWD, Name, Command, Summary string
	Timestamp, Message, Content, Output             json.RawMessage
	Display                                         *bool
	Cancelled                                       bool
	ExitCode                                        int
}

type piHistory struct {
	header  piHistoryEntry
	chain   []piHistoryEntry
	name    string
	damaged bool
}

type piHistoryBlock struct {
	Type, ID, Name, Text, Thinking, Content, Data, URL, Path string
	Arguments                                                json.RawMessage
	Source                                                   struct{ Type, Data, Path string }
	ImageURL                                                 json.RawMessage   `json:"image_url,omitempty"`
	ImageURLCamel                                            json.RawMessage   `json:"imageUrl,omitempty"`
	InlineData                                               *historyImageData `json:"inlineData,omitempty"`
	InlineDataSnake                                          *historyImageData `json:"inline_data,omitempty"`
}

type piHistoryMessage struct {
	Role, StopReason, ErrorMessage, ToolCallID string
	Content                                    json.RawMessage
	IsError                                    bool
}

func (s *Server) piSessionsRoot() string {
	expand := func(value string) string {
		if relative, ok := strings.CutPrefix(filepath.ToSlash(value), "~/"); ok {
			return filepath.Join(s.home, filepath.FromSlash(relative))
		}
		return value
	}
	if configured := os.Getenv("PI_CODING_AGENT_SESSION_DIR"); configured != "" {
		return expand(configured)
	}
	agent := expand(os.Getenv("PI_CODING_AGENT_DIR"))
	if agent == "" {
		agent = filepath.Join(s.home, ".pi", "agent")
	}
	var settings struct{ SessionDir string }
	if payload, err := os.ReadFile(filepath.Join(agent, "settings.json")); err == nil &&
		json.Unmarshal(payload, &settings) == nil && filepath.IsAbs(expand(settings.SessionDir)) {
		return expand(settings.SessionDir)
	}
	return filepath.Join(agent, "sessions")
}

func readPiHistory(ctx context.Context, path string, summary bool) (piHistory, error) {
	file, err := os.Open(path)
	if err != nil {
		return piHistory{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return piHistory{}, errors.Join(errors.New("Pi session must be a regular file"), err)
	}
	const headLimit = 256 * 1024
	var incoming io.Reader = file
	if summary {
		incoming = io.LimitReader(file, headLimit)
	}
	scanner := bufio.NewScanner(incoming)
	scanner.Buffer(make([]byte, 32*1024), attachments.MaxBytes*8)
	var history piHistory
	var leaf string
	entries := make(map[string]piHistoryEntry)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return piHistory{}, err
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var entry piHistoryEntry
		if json.Unmarshal([]byte(line), &entry) != nil {
			history.damaged = true
			continue
		}
		if entry.Type == "session_info" && strings.TrimSpace(entry.Name) != "" {
			history.name = strings.TrimSpace(entry.Name)
		}
		if entry.Type == "session" && history.header.ID == "" {
			history.header = entry
		}
		if entry.Type != "session" && entry.ID != "" {
			entries[entry.ID], leaf = entry, entry.ID
		}
	}
	if err := scanner.Err(); err != nil {
		return piHistory{}, err
	}
	if summary && info.Size() > headLimit {
		const tailLimit = 64 * 1024
		tail := make([]byte, tailLimit)
		if _, err := file.ReadAt(tail, info.Size()-tailLimit); err == nil {
			for _, line := range strings.Split(string(tail), "\n") {
				var entry piHistoryEntry
				if json.Unmarshal([]byte(line), &entry) == nil && entry.Type == "session_info" &&
					strings.TrimSpace(entry.Name) != "" {
					history.name = strings.TrimSpace(entry.Name)
				}
			}
		}
	}
	for leaf != "" {
		entry, found := entries[leaf]
		if !found {
			break
		}
		history.chain = append(history.chain, entry)
		delete(entries, leaf)
		leaf = entry.ParentID
	}
	return history, nil
}

func piContentText(raw json.RawMessage) string {
	var direct string
	if json.Unmarshal(raw, &direct) == nil {
		return direct
	}
	var blocks []piHistoryBlock
	if json.Unmarshal(raw, &blocks) != nil {
		var object struct {
			Text  string
			Parts []piHistoryBlock
		}
		if json.Unmarshal(raw, &object) == nil {
			if object.Text != "" {
				return object.Text
			}
			blocks = object.Parts
		}
	}
	var texts []string
	hasImage := false
	for _, block := range blocks {
		value := block.Text
		if value == "" {
			value = block.Content
		}
		if value != "" {
			texts = append(texts, value)
		}
		hasImage = hasImage || strings.Contains(block.Type, "image")
	}
	if len(texts) == 0 && hasImage {
		return "[图片]"
	}
	return strings.Join(texts, "\n")
}

func (p piHistory) firstPrompt() (string, bool) {
	for i := len(p.chain) - 1; i >= 0; i-- {
		entry := p.chain[i]
		switch entry.Type {
		case "message":
			var message piHistoryMessage
			if json.Unmarshal(entry.Message, &message) == nil && message.Role == "user" {
				if prompt := piContentText(message.Content); strings.TrimSpace(prompt) != "" {
					return prompt, true
				}
			}
		case "bashExecution":
			return "! " + entry.Command, true
		}
	}
	return "", false
}

func (s *Server) piTranscript(ctx context.Context, history piHistory, fallback int64) importTranscript {
	builder := transcriptBuilder{positions: make(map[string]int)}
	started := agenthistory.ParseTime(history.header.Timestamp, fallback)
	for i := len(history.chain) - 1; i >= 0; i-- {
		entry := history.chain[i]
		at := agenthistory.ParseTime(entry.Timestamp, started)
		switch entry.Type {
		case "bashExecution":
			builder.user("bash:"+entry.ID, "! "+entry.Command, at, nil)
			status, turn := "done", "completed"
			if entry.Cancelled {
				status, turn = "interrupted", "interrupted"
			} else if entry.ExitCode != 0 {
				status = "failed"
			}
			builder.tool(entry.ID, "bash", encodeJSON(map[string]string{"command": entry.Command}), printableTranscriptValue(entry.Output), status, at)
			builder.finish(turn)
		case "compaction":
			builder.put("compact:"+entry.ID, at, chatItem{"kind": "notice", "level": "info", "text": "对话上下文已压缩"})
		case "branch_summary", "custom_message":
			if entry.Type == "branch_summary" || entry.Display == nil || *entry.Display {
				body := entry.Summary
				if body == "" {
					body = piContentText(entry.Content)
				}
				if body != "" {
					builder.put("context:"+entry.ID, at, chatItem{"kind": "notice", "level": "info", "text": body})
				}
			}
		case "message":
			s.projectPiMessage(ctx, &builder, entry, at, history.header.CWD)
		}
	}
	builder.finish("completed")
	if history.damaged {
		builder.notice("damaged-records", "来源中有无法解析的记录，已保留其他可读取的历史。", started)
	}
	return builder.transcript
}

func (s *Server) projectPiMessage(ctx context.Context, builder *transcriptBuilder, entry piHistoryEntry, at int64, cwd string) {
	var message piHistoryMessage
	if json.Unmarshal(entry.Message, &message) != nil {
		return
	}
	switch message.Role {
	case "user":
		images := s.importImages(ctx, builder, message.Content, cwd, at)
		builder.user(entry.ID, piContentText(message.Content), at, images)
	case "assistant":
		var blocks []piHistoryBlock
		if json.Unmarshal(message.Content, &blocks) != nil {
			builder.assistant(entry.ID+":0", piContentText(message.Content), at, false)
		}
		for index, block := range blocks {
			id := entry.ID + ":" + strconv.Itoa(index)
			switch block.Type {
			case "text":
				builder.assistant(id, block.Text, at, false)
			case "thinking":
				builder.assistant(id, block.Thinking, at, true)
			case "toolCall":
				builder.tool(block.ID, block.Name, block.Arguments, nil, "interrupted", at)
			}
		}
		if message.StopReason == "error" || message.StopReason == "aborted" {
			if message.ErrorMessage != "" {
				builder.notice("error:"+entry.ID, message.ErrorMessage, at)
			}
			status := "failed"
			if message.StopReason == "aborted" {
				status = "interrupted"
			}
			builder.finish(status)
		}
	case "toolResult":
		images := s.importImages(ctx, builder, message.Content, cwd, at)
		builder.result(message.ToolCallID, protocol.ClipText(piContentText(message.Content), 20_000), at, message.IsError, images)
	}
}
