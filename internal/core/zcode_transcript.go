package core

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"helico/internal/agenthistory"
	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) zcodeHistoryDatabase() string {
	if configured := strings.TrimSpace(os.Getenv("ZCODE_SESSION_DB_PATH")); configured != "" {
		return configured
	}
	return filepath.Join(s.home, ".zcode", "cli", "db", "db.sqlite")
}

func (s *Server) scanZCodeHistory(ctx context.Context, cutoff int64, target string) ([]nativeSession, error) {
	file, err := filepath.Abs(s.zcodeHistoryDatabase())
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() {
		if errors.Is(err, os.ErrNotExist) {
			err = nil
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
	rows, err := agenthistory.Rows(ctx, tx, `
		SELECT s.id, s.directory, s.title, s.title_source, s.time_created, s.time_updated, (
			SELECT p.data FROM message m JOIN part p ON p.message_id = m.id
			WHERE m.session_id = s.id AND json_extract(m.data, '$.role') = 'user'
			  AND json_extract(m.data, '$.semantics.origin') = 'real_user'
			  AND COALESCE(json_extract(m.data, '$.semantics.uiVisibility'), '') != 'hidden'
			  AND json_extract(p.data, '$.type') = 'text'
			ORDER BY m.time_created, m.sequence, p.sequence LIMIT 1
		) AS prompt
		FROM session s
		WHERE s.parent_id IS NULL AND s.task_type = 'interactive' AND s.time_deleted IS NULL
		  AND s.time_updated >= ? AND (? = '' OR s.id = ?)
		ORDER BY s.time_updated DESC`, cutoff, target, target)
	if err != nil {
		return nil, err
	}
	var sessions []nativeSession
	for _, row := range rows {
		id := row.Text("id")
		var content agenthistory.Object
		_ = json.Unmarshal([]byte(row.Text("prompt")), &content)
		prompt := strings.TrimSpace(content.Text("text"))
		if !validExternalSessionID(id) || prompt == "" {
			continue
		}
		sessions = append(sessions, nativeSession{path: file, resumeID: id, named: row.Text("title_source") == "custom", externalSession: externalSession{
			Agent: "zcode", SessionID: id, CWD: row.Text("directory"), Title: agenthistory.FirstText(strings.TrimSpace(row.Text("title")), transcriptTitle(prompt, 80)),
			FirstPrompt: transcriptTitle(prompt, 200), StartedAt: agenthistory.ParseTime(row["time_created"], 0),
			UpdatedAt: agenthistory.ParseTime(row["time_updated"], 0), Continuation: "native",
		}})
	}
	return sessions, nil
}

func (s *Server) readZCodeHistory(ctx context.Context, source nativeSession) (importTranscript, error) {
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
	var cwd string
	err = tx.QueryRowContext(ctx, `SELECT directory FROM session WHERE id = ?
		AND parent_id IS NULL AND task_type = 'interactive' AND time_deleted IS NULL`, source.SessionID).Scan(&cwd)
	if errors.Is(err, sql.ErrNoRows) || err == nil && cwd != source.CWD {
		return importTranscript{}, protocol.Reject("session-not-found", "ZCode 会话记录已变更，请重新读取")
	}
	if err != nil {
		return importTranscript{}, err
	}
	rows, err := agenthistory.Rows(ctx, tx, `
		SELECT m.id AS message, m.time_created AS at, m.data, p.id AS part, p.data AS part_data
		FROM message m LEFT JOIN part p ON p.message_id = m.id
		WHERE m.session_id = ? ORDER BY m.time_created, m.sequence, p.sequence`, source.SessionID)
	if err != nil {
		return importTranscript{}, err
	}
	return projectZCodeHistory(rows), nil
}

func projectZCodeHistory(rows []agenthistory.Object) importTranscript {
	type turn struct {
		id, ref, reply string
		start, end     int64
		failed         bool
	}
	type prompt struct {
		at    int64
		parts []string
	}
	var turns []*turn
	byTurn := map[string]*turn{}
	var refs []string
	users := map[string]*prompt{}
	builder := transcriptBuilder{positions: map[string]int{}}
	for _, row := range rows {
		msg, partID := row.Text("message"), row.Text("part")
		data := agenthistory.ParseObject(row.Text("data"))
		role := data.Text("role")
		if msg == "" || role == "" {
			continue
		}
		at := agenthistory.ParseTime(row["at"], 0)
		turnID := agenthistory.FirstText(data.Fields("anchor").Text("turnId"), msg)
		active := byTurn[turnID]
		if active == nil {
			active = &turn{id: turnID, start: at}
			byTurn[turnID] = active
			turns = append(turns, active)
		}
		active.end = max(active.end, at)
		var part agenthistory.Object
		_ = json.Unmarshal([]byte(row.Text("part_data")), &part)
		name, text := part.Text("type"), part.Text("text")
		semantics := data.Fields("semantics")
		if role == "user" && semantics.Text("origin") == "real_user" && semantics.Text("uiVisibility") != "hidden" {
			if name == "text" && strings.TrimSpace(text) != "" {
				if users[msg] == nil {
					users[msg] = &prompt{at: at}
					refs = append(refs, msg)
				}
				users[msg].parts = append(users[msg].parts, text)
				active.ref = agenthistory.FirstText(active.ref, msg)
			}
			continue
		}
		if role != "assistant" {
			continue
		}
		active.failed = active.failed || historyTruthy(data["error"])
		if partID == "" {
			continue
		}
		switch name {
		case "text":
			if strings.TrimSpace(text) != "" {
				builder.put("m:"+partID, at, chatItem{"kind": "assistant", "text": text, "streaming": false})
				active.reply = text
			}
		case "reasoning":
			builder.assistant(partID, text, at, true)
		case "tool":
			projectZCodeHistoryTool(&builder, partID, part, at)
		case "compaction":
			builder.put("n:"+partID, at, chatItem{"kind": "notice", "level": "info", "text": "对话上下文已压缩"})
		}
	}
	for _, ref := range refs {
		user := users[ref]
		text := strings.Join(user.parts, "\n")
		builder.put("u:"+ref, user.at, chatItem{"kind": "user", "text": text, "images": []chatImage{}})
		builder.ref = ref
		builder.message("user", text, user.at)
	}
	for _, active := range turns {
		if active.ref == "" {
			continue
		}
		state := "completed"
		if active.failed {
			state = "failed"
		}
		builder.put("turn:"+active.id, active.end, chatItem{"kind": "turn", "state": state, "error": nil,
			"durationMs": active.end - active.start, "usage": nil, "providerRef": active.id})
		if active.reply != "" {
			builder.ref = active.ref
			builder.message("assistant", active.reply, active.end)
		}
	}
	slices.SortStableFunc(builder.transcript.items, func(a, b chatItem) int {
		if order := cmp.Compare(importNumber(a["at"]), importNumber(b["at"])); order != 0 {
			return order
		}
		return cmp.Compare(zcodeHistoryItemOrder(a), zcodeHistoryItemOrder(b))
	})
	slices.SortStableFunc(builder.transcript.messages, func(a, b store.ChatMessage) int { return cmp.Compare(a.CreatedAt, b.CreatedAt) })
	return builder.transcript
}

func zcodeHistoryItemOrder(item chatItem) int {
	switch item["kind"] {
	case "user":
		return 0
	case "turn":
		return 2
	default:
		return 1
	}
}

func projectZCodeHistoryTool(builder *transcriptBuilder, partID string, part agenthistory.Object, at int64) {
	name := part.Text("tool")
	if name == "" || slices.Contains([]string{"AskUserQuestion", "ExitPlanMode", "TodoWrite", "TodoRead", "ToolSearch"}, name) {
		return
	}
	state := part.Fields("state")
	item := claudeHistoryTool(name, state["input"])
	delete(item, "description")
	item["output"] = optionalText(protocol.ClipText(agenthistory.FirstText(state.Text("output"), state.Text("error")), 20_000))
	switch state.Text("status") {
	case "completed":
		item["status"] = "done"
		if name == "Bash" {
			item["execution"] = map[string]any{"status": "completed", "exitCode": nil}
		}
	case "error":
		item["status"] = "failed"
		if name == "Bash" {
			item["execution"] = map[string]any{"status": "failed", "exitCode": nil}
		}
	}
	builder.put("t:"+agenthistory.FirstText(part.Text("callID"), partID), at, item)
}
