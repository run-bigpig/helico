package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"helico/internal/agenthistory"
	"helico/internal/store"
)

func joinedHistoryText(first, second string) string {
	if first == "" || second == "" {
		return first + second
	}
	return first + "\n" + second
}

func historyTruthy(value json.RawMessage) bool {
	switch string(value) {
	case "", "null", "false", "0", `""`:
		return false
	default:
		return true
	}
}

func fileHistoryText(raw json.RawMessage) string {
	var direct string
	if json.Unmarshal(raw, &direct) == nil {
		return direct
	}
	var parts []agenthistory.Object
	if json.Unmarshal(raw, &parts) != nil {
		var object agenthistory.Object
		_ = json.Unmarshal(raw, &object)
		if text := object.Text("text"); text != "" {
			return text
		}
		parts = object.List("parts")
	}
	var content []string
	image := false
	for _, part := range parts {
		text := part.Text("text")
		if text == "" {
			text = part.Text("content")
		}
		if text != "" {
			content = append(content, text)
		}
		image = image || strings.Contains(part.Text("type"), "image") || len(part["inlineData"]) != 0 || len(part["inline_data"]) != 0
	}
	if len(content) == 0 && image {
		return "[图片]"
	}
	return strings.Join(content, "\n")
}

func kimiHistoryDirectory(file string) string {
	return filepath.Dir(filepath.Dir(filepath.Dir(file)))
}

func fileAgentHistoryMetadata(ctx context.Context, agent, home string) (map[string]string, error) {
	result := map[string]string{}
	if agent == "kimi" {
		err := scanTranscript(ctx, filepath.Join(home, "session_index.jsonl"), false, func(raw []byte) bool {
			var entry agenthistory.Object
			if json.Unmarshal(raw, &entry) == nil && entry.Text("sessionId") != "" && entry.Text("workDir") != "" {
				result[entry.Text("sessionId")] = entry.Text("workDir")
			}
			return true
		})
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		return result, err
	}
	raw, err := os.ReadFile(filepath.Join(home, "projects.json"))
	if errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	var projects agenthistory.Object
	if err := json.Unmarshal(raw, &projects); err != nil {
		return nil, err
	}
	folders := projects.Fields("projects")
	for folder, value := range folders {
		var alias string
		if json.Unmarshal(value, &alias) != nil {
			alias = folders.Fields(folder).Text("name")
		}
		if alias != "" {
			result[alias] = folder
		}
	}
	return result, nil
}

func (s *Server) readFileAgentHistory(ctx context.Context, agent, file string, modified int64, metadata map[string]string, summary bool) (nativeSession, importTranscript, error) {
	if metadata == nil && (agent == "kimi" || agent == "gemini") {
		var err error
		metadata, err = fileAgentHistoryMetadata(ctx, agent, s.cliHistoryHome(agent))
		if err != nil {
			return nativeSession{}, importTranscript{}, err
		}
	}
	var records []agenthistory.Object
	damaged := false
	if filepath.Ext(file) == ".json" {
		raw, err := os.ReadFile(file)
		if err != nil {
			return nativeSession{}, importTranscript{}, err
		}
		var document agenthistory.Object
		if err := json.Unmarshal(raw, &document); err != nil {
			return nativeSession{}, importTranscript{}, err
		}
		records = []agenthistory.Object{document}
	} else {
		err := scanTranscript(ctx, file, summary, func(raw []byte) bool {
			if len(strings.TrimSpace(string(raw))) == 0 {
				return true
			}
			var record agenthistory.Object
			if json.Unmarshal(raw, &record) != nil || record == nil {
				damaged = true
			}
			records = append(records, record)
			return true
		})
		if err != nil {
			return nativeSession{}, importTranscript{}, err
		}
	}

	builder := transcriptBuilder{positions: map[string]int{}}
	var source nativeSession
	var err error
	switch agent {
	case "kimi":
		source, err = s.projectKimiHistory(ctx, &builder, file, modified, records, metadata, summary)
	case "gemini":
		source = s.projectGeminiHistory(ctx, &builder, file, modified, records, metadata, summary)
	case "dsh":
		source, err = s.projectDSHHistory(ctx, &builder, file, modified, records, summary)
	case "codebuddy":
		source = s.projectCodeBuddyHistory(ctx, &builder, file, modified, records, summary)
	}
	if err != nil {
		return nativeSession{}, importTranscript{}, err
	}
	if source.SessionID == "" || source.CWD == "" {
		return nativeSession{}, importTranscript{}, nil
	}
	builder.finish("completed")
	prompt := slices.IndexFunc(builder.transcript.messages, func(message store.ChatMessage) bool { return message.Role == "user" })
	if prompt == -1 {
		return nativeSession{}, importTranscript{}, nil
	}
	text := builder.transcript.messages[prompt].Text
	if strings.TrimSpace(text) == "" {
		text = "[图片]"
	}
	source.FirstPrompt = transcriptTitle(text, 200)
	if source.Title == "" {
		source.Title = transcriptTitle(text, 80)
	}
	if damaged && !summary {
		builder.notice("damaged-records", "来源中有无法解析的记录，已保留其他可读取的历史。", source.StartedAt)
	}
	return source, builder.transcript, nil
}

func (s *Server) projectKimiHistory(ctx context.Context, b *transcriptBuilder, file string, modified int64, records []agenthistory.Object, workdirs map[string]string, summary bool) (nativeSession, error) {
	dir := kimiHistoryDirectory(file)
	id := filepath.Base(dir)
	cwd := workdirs[id]
	if cwd == "" {
		return nativeSession{}, nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		return nativeSession{}, err
	}
	var state agenthistory.Object
	if err := json.Unmarshal(raw, &state); err != nil {
		return nativeSession{}, err
	}
	title := strings.TrimSpace(state.Text("title"))
	started := agenthistory.ParseTime(state["createdAt"], modified)
	for index, row := range records {
		at := agenthistory.ParseTime(row["time"], modified)
		switch row.Text("type") {
		case "turn.prompt", "turn.steer":
			origin := row.Fields("origin")
			kind := origin.Text("kind")
			slash := kind == "skill_activation" && origin.Text("trigger") == "user-slash"
			if kind != "" && kind != "user" && !slash {
				continue
			}
			parts := slices.DeleteFunc(row.List("input"), func(part agenthistory.Object) bool {
				source := part.Fields("meta")["source"]
				return len(source) != 0 && string(source) != "null" && string(source) != `""`
			})
			content := encodeJSON(parts)
			prompt := fileHistoryText(content)
			if slash {
				prompt = strings.TrimSpace("/" + origin.Text("skillName") + " " + origin.Text("skillArgs"))
			}
			ref := row.Text("promptId")
			if ref == "" {
				ref = row.Text("messageId")
			}
			if ref == "" {
				ref = fmt.Sprintf("prompt:%d", index)
			}
			var images []chatImage
			if !summary {
				images = s.importImages(ctx, b, content, cwd, at)
			}
			b.user(ref, prompt, at, images)
		case "context.append_loop_event":
			if summary {
				continue
			}
			event := row.Fields("event")
			switch event.Text("type") {
			case "content.part":
				part := event.Fields("part")
				text := part.Text("text")
				if text == "" {
					text = part.Text("think")
				}
				id := event.Text("uuid")
				if id == "" {
					id = fmt.Sprintf("part:%d", index)
				}
				b.assistant(id, text, at, part.Text("type") == "think")
			case "tool.call":
				b.tool(event.Text("toolCallId"), event.Text("name"), event["args"], nil, "interrupted", at)
			case "tool.result":
				result := event.Fields("result")
				failed := string(result["isError"]) == "true"
				images := s.importImages(ctx, b, result["output"], cwd, at)
				b.result(event.Text("toolCallId"), derefText(printableTranscriptValue(result["output"])), at, failed, images)
			}
		case "turn.end":
			status := row.Text("status")
			if status != "interrupted" && status != "failed" {
				status = "completed"
			}
			b.finish(status)
		}
	}
	return nativeSession{path: file, resumeID: id, named: title != "", externalSession: externalSession{
		Agent: "kimi", SessionID: id, CWD: cwd, Title: title, StartedAt: started, UpdatedAt: modified, Continuation: "native",
	}}, nil
}

func (s *Server) projectGeminiHistory(ctx context.Context, b *transcriptBuilder, file string, modified int64, records []agenthistory.Object, aliases map[string]string, summary bool) nativeSession {
	meta := agenthistory.Object{}
	messages := map[string]agenthistory.Object{}
	var order []string
	absorb := func(message agenthistory.Object) {
		if id := message.Text("id"); id != "" {
			if _, found := messages[id]; !found {
				order = append(order, id)
			}
			messages[id] = message
		}
	}
	update := func(patch agenthistory.Object, reset bool) {
		for key, value := range patch {
			if key != "messages" {
				meta[key] = value
			}
		}
		if items := patch.List("messages"); items != nil {
			if reset {
				clear(messages)
				order = nil
			}
			for _, item := range items {
				absorb(item)
			}
		}
	}
	for _, row := range records {
		switch {
		case row.Text("$rewindTo") != "":
			index := max(0, slices.Index(order, row.Text("$rewindTo")))
			for _, id := range order[index:] {
				delete(messages, id)
			}
			order = order[:index]
		case row.Text("id") != "":
			absorb(row)
		case row["$set"] != nil:
			update(row.Fields("$set"), true)
		case row.Text("sessionId") != "":
			update(row, false)
		}
	}
	id := meta.Text("sessionId")
	if id == "" || meta.Text("kind") == "subagent" {
		return nativeSession{}
	}
	project := filepath.Dir(filepath.Dir(file))
	cwd := meta.Text("cwd")
	if cwd == "" {
		var dirs []string
		if json.Unmarshal(meta["directories"], &dirs) == nil && len(dirs) > 0 {
			cwd = dirs[0]
		}
	}
	if cwd == "" {
		data, _ := os.ReadFile(filepath.Join(project, ".project_root"))
		cwd = strings.TrimSpace(string(data))
	}
	if cwd == "" {
		cwd = aliases[filepath.Base(project)]
	}
	started := agenthistory.ParseTime(meta["startTime"], modified)
	for _, id := range order {
		message := messages[id]
		at := agenthistory.ParseTime(message["timestamp"], started)
		switch message.Text("type") {
		case "user":
			prompt := fileHistoryText(message["content"])
			if prompt == "" {
				prompt = fileHistoryText(message["message"])
			}
			if strings.HasPrefix(strings.TrimSpace(prompt), "<session_context>") {
				continue
			}
			var images []chatImage
			if !summary {
				images = s.importImages(ctx, b, message["content"], cwd, at)
			}
			b.user(id, prompt, at, images)
		case "gemini", "assistant":
			if summary {
				continue
			}
			for index, thought := range message.List("thoughts") {
				text := thought.Text("text")
				if text == "" {
					text = thought.Text("description")
				}
				b.assistant(fmt.Sprintf("%s:thought:%d", id, index), text, at, true)
			}
			b.assistant(id, fileHistoryText(message["content"]), at, false)
			for _, tool := range message.List("toolCalls") {
				status := historyToolStatus(tool.Text("status"), tool["result"])
				b.tool(tool.Text("id"), tool.Text("name"), tool["args"], printableTranscriptValue(tool["result"]), status, at)
			}
		}
	}
	return nativeSession{path: file, externalSession: externalSession{
		Agent: "gemini", SessionID: id, CWD: cwd, Title: strings.TrimSpace(meta.Text("summary")),
		StartedAt: started, UpdatedAt: modified, Continuation: "handoff",
	}}
}

func historyToolStatus(state string, result json.RawMessage) string {
	state = strings.ToLower(state)
	switch {
	case strings.Contains(state, "error") || strings.Contains(state, "fail"):
		return "failed"
	case strings.Contains(state, "denied") || strings.Contains(state, "reject"):
		return "denied"
	case state == "" && result != nil && string(result) != "null":
		return "done"
	}
	for _, done := range []string{"complete", "done", "success", "finished"} {
		if strings.Contains(state, done) {
			return "done"
		}
	}
	return "interrupted"
}
