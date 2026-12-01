package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"helico/internal/agenthistory"
	"helico/internal/protocol"
)

type openCodeHistorySession struct {
	source nativeSession
	v2     bool
}

func (s *Server) openCodeHistoryDatabase() string {
	home := os.Getenv("XDG_DATA_HOME")
	if home == "" {
		home = filepath.Join(s.home, ".local", "share")
	}
	return filepath.Join(home, "opencode", "opencode.db")
}

func openCodeHistorySessions(ctx context.Context, tx *sql.Tx, file, target string) ([]openCodeHistorySession, error) {
	tableRows, err := agenthistory.Rows(ctx, tx, "SELECT name FROM sqlite_master WHERE type = 'table' AND name IN ('session', 'session_v2', 'message', 'part', 'session_message')")
	if err != nil {
		return nil, err
	}
	tables := map[string]bool{}
	for _, row := range tableRows {
		tables[row.Text("name")] = true
	}
	if !tables["session"] && !tables["session_v2"] {
		return nil, errors.New("OpenCode history database has no supported session table")
	}
	byID := map[string]openCodeHistorySession{}
	for _, variant := range []struct {
		table, messages string
		v2              bool
	}{
		{"session_v2", "session_message", true},
		{"session", "message", false},
	} {
		if !tables[variant.table] || !tables[variant.messages] || !variant.v2 && !tables["part"] {
			continue
		}
		var rows []agenthistory.Object
		if target == "" {
			rows, err = agenthistory.Rows(ctx, tx, "SELECT * FROM "+variant.table)
		} else {
			rows, err = agenthistory.Rows(ctx, tx, "SELECT * FROM "+variant.table+" WHERE id = ?", target)
		}
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			id := row.Text("id")
			if !validExternalSessionID(id) {
				continue
			}
			modified := agenthistory.ParseTime(row["time_updated"], 0)
			if existing, found := byID[id]; found && existing.source.UpdatedAt > modified {
				continue
			}
			byID[id] = openCodeHistorySession{v2: variant.v2, source: nativeSession{path: file, resumeID: id, externalSession: externalSession{
				Agent: "opencode", SessionID: id, CWD: row.Text("directory"), Title: row.Text("title"),
				StartedAt: agenthistory.ParseTime(row["time_created"], 0), UpdatedAt: modified, Continuation: "native",
			}}}
			if row.Text("parent_id") != "" || agenthistory.ParseTime(row["time_deleted"], 0) != 0 || agenthistory.ParseTime(row["time_archived"], 0) != 0 {
				// The latest record controls visibility across both schema generations.
				excluded := byID[id]
				excluded.source.CWD = ""
				byID[id] = excluded
			}
		}
	}
	var sessions []openCodeHistorySession
	for _, each := range byID {
		if each.source.CWD != "" {
			sessions = append(sessions, each)
		}
	}
	slices.SortFunc(sessions, func(a, b openCodeHistorySession) int { return strings.Compare(a.source.SessionID, b.source.SessionID) })
	return sessions, nil
}

func (s *Server) scanOpenCodeHistory(ctx context.Context, cutoff int64, target string) ([]nativeSession, error) {
	file, err := filepath.Abs(s.openCodeHistoryDatabase())
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(file); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	db, err := agenthistory.OpenDatabase(file)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	records, err := openCodeHistorySessions(ctx, tx, file, target)
	if err != nil {
		return nil, err
	}
	var sessions []nativeSession
	for _, record := range records {
		source := record.source
		if source.UpdatedAt < cutoff {
			continue
		}
		query := "SELECT p.data FROM message m JOIN part p ON p.message_id = m.id WHERE m.session_id = ? AND json_extract(m.data, '$.role') = 'user' AND json_extract(p.data, '$.type') = 'text' ORDER BY m.time_created, p.time_created LIMIT 1"
		if record.v2 {
			query = "SELECT data FROM session_message WHERE session_id = ? AND type = 'user' ORDER BY seq LIMIT 1"
		}
		rows, err := agenthistory.Rows(ctx, tx, query, source.SessionID)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			continue
		}
		payload := agenthistory.ParseObject(rows[0].Text("data"))
		prompt := payload.Text("text")
		if prompt == "" {
			content := payload["parts"]
			if content == nil {
				content = payload["content"]
			}
			prompt = fileHistoryText(content)
		}
		source.FirstPrompt = transcriptTitle(prompt, 200)
		if source.Title == "" {
			source.Title = transcriptTitle(prompt, 80)
		}
		sessions = append(sessions, source)
	}
	return sessions, nil
}

type openCodeHistoryPart struct {
	id   string
	data agenthistory.Object
}

func openCodeHistoryParts(ctx context.Context, tx *sql.Tx, v2 bool, id string, data agenthistory.Object) ([]openCodeHistoryPart, error) {
	var parts []openCodeHistoryPart
	if v2 {
		inline := data.List("parts")
		if inline == nil {
			inline = data.List("content")
		}
		for index, part := range inline {
			parts = append(parts, openCodeHistoryPart{fmt.Sprintf("%s:%d", id, index), part})
		}
	} else {
		rows, err := agenthistory.Rows(ctx, tx, "SELECT id, data FROM part WHERE message_id = ? ORDER BY time_created, rowid", id)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			parts = append(parts, openCodeHistoryPart{row.Text("id"), agenthistory.ParseObject(row.Text("data"))})
		}
	}
	return parts, nil
}

func openCodeHistoryImages(parts []agenthistory.Object) json.RawMessage {
	for _, part := range parts {
		if part.Text("type") == "file" && strings.HasPrefix(part.Text("mime"), "image/") {
			part["type"] = encodeJSON("image")
		}
	}
	return encodeJSON(parts)
}

func (s *Server) readOpenCodeHistory(ctx context.Context, source nativeSession) (importTranscript, error) {
	db, err := agenthistory.OpenDatabase(source.path)
	if err != nil {
		return importTranscript{}, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return importTranscript{}, err
	}
	defer tx.Rollback()
	sessions, err := openCodeHistorySessions(ctx, tx, source.path, source.SessionID)
	if err != nil {
		return importTranscript{}, err
	}
	if len(sessions) != 1 || sessions[0].source.CWD != source.CWD {
		return importTranscript{}, protocol.Reject("session-not-found", "OpenCode 会话记录已变更，请重新读取")
	}
	v2 := sessions[0].v2
	query := "SELECT id, data, time_created FROM message WHERE session_id = ? ORDER BY time_created, rowid"
	if v2 {
		query = "SELECT * FROM session_message WHERE session_id = ? ORDER BY seq"
	}
	rows, err := agenthistory.Rows(ctx, tx, query, source.SessionID)
	if err != nil {
		return importTranscript{}, err
	}
	builder := transcriptBuilder{positions: map[string]int{}}
	for _, row := range rows {
		id, data := row.Text("id"), agenthistory.ParseObject(row.Text("data"))
		role := data.Text("role")
		if role == "" {
			role = row.Text("type")
		}
		if id == "" || role != "user" && role != "assistant" {
			continue
		}
		at := agenthistory.ParseTime(data.Fields("time")["created"], agenthistory.ParseTime(row["time_created"], source.StartedAt))
		parts, err := openCodeHistoryParts(ctx, tx, v2, id, data)
		if err != nil {
			return importTranscript{}, err
		}
		if role == "user" {
			if string(data["synthetic"]) == "true" || data.Fields("semantics").Text("uiVisibility") == "hidden" {
				continue
			}
			var visible []agenthistory.Object
			var text []string
			for _, part := range parts {
				if string(part.data["synthetic"]) == "true" || string(part.data["ignored"]) == "true" {
					continue
				}
				visible = append(visible, part.data)
				if part.data.Text("type") == "text" {
					text = append(text, part.data.Text("text"))
				}
			}
			prompt := strings.Join(text, "\n")
			if prompt == "" {
				prompt = fileHistoryText(data["text"])
			}
			images := s.importImages(ctx, &builder, openCodeHistoryImages(visible), source.CWD, at)
			builder.user(id, prompt, at, images)
			continue
		}
		for _, part := range parts {
			switch part.data.Text("type") {
			case "text", "reasoning":
				builder.assistant(part.id, part.data.Text("text"), at, part.data.Text("type") == "reasoning")
			case "tool", "tool-call":
				s.projectOpenCodeHistoryTool(ctx, &builder, part, source.CWD, at)
			}
		}
	}
	builder.finish("completed")
	return builder.transcript, nil
}

func (s *Server) projectOpenCodeHistoryTool(ctx context.Context, builder *transcriptBuilder, part openCodeHistoryPart, cwd string, at int64) {
	data := part.data
	id := data.Text("callID")
	if id == "" {
		id = data.Text("id")
	}
	if id == "" {
		id = part.id
	}
	name := data.Text("tool")
	if name == "" {
		name = data.Text("name")
	}
	state := data.Fields("state")
	input := state["input"]
	if input == nil {
		input = data["input"]
	}
	output := state["output"]
	if output == nil {
		output = state["error"]
	}
	if output == nil && state["content"] != nil {
		output = encodeJSON(fileHistoryText(state["content"]))
	}
	if output == nil {
		output = data["output"]
	}
	status := state.Text("status")
	if status == "" {
		status = data.Text("status")
	}
	builder.tool(id, name, input, printableTranscriptValue(output), historyToolStatus(status, nil), at)
	if images := s.importImages(ctx, builder, openCodeHistoryImages(state.List("content")), cwd, at); len(images) != 0 {
		if index, exists := builder.positions["t:"+id]; exists {
			builder.transcript.items[index]["images"] = images
		}
	}
}
