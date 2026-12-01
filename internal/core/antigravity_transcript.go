package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"

	"helico/internal/agenthistory"
	"helico/internal/protocol"
)

func (s *Server) antigravityHistoryRoot() string {
	home := os.Getenv("GEMINI_HOME")
	if home == "" {
		home = filepath.Join(s.home, ".gemini")
	} else if relative, found := strings.CutPrefix(filepath.ToSlash(home), "~/"); found {
		home = filepath.Join(s.home, filepath.FromSlash(relative))
	}
	return filepath.Join(home, "antigravity-acp", "conversations")
}

func (s *Server) scanAntigravityHistory(ctx context.Context, cutoff int64, target string) ([]nativeSession, []map[string]string, error) {
	root, err := filepath.Abs(s.antigravityHistoryRoot())
	if err != nil {
		return nil, nil, err
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var sessions []nativeSession
	var warnings []map[string]string
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		path := filepath.Join(root, entry.Name())
		id, database := strings.CutSuffix(entry.Name(), ".db")
		if !database || !entry.Type().IsRegular() || !validExternalSessionID(id) || target != "" && target != id {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.Size() == 0 {
			continue
		}
		modified := agenthistory.Modified(path, info)
		if modified < cutoff {
			continue
		}
		cwd, err := antigravityHistoryWorkingDirectory(path)
		if err == nil && cwd == "" {
			continue
		}
		var transcript importTranscript
		if err == nil {
			transcript, err = antigravityHistorySteps(ctx, path, modified, true)
		}
		if err != nil {
			if len(warnings) < 50 {
				warnings = append(warnings, map[string]string{"agent": "antigravity", "message": "无法读取 Antigravity ACP 会话：" + path})
			}
			continue
		}
		if len(transcript.messages) == 0 {
			continue
		}
		first := transcript.messages[0]
		sessions = append(sessions, nativeSession{path: path, resumeID: id, externalSession: externalSession{
			Agent: "antigravity", SessionID: id, CWD: cwd, Title: transcriptTitle(first.Text, 80),
			FirstPrompt: transcriptTitle(first.Text, 200), StartedAt: first.CreatedAt, UpdatedAt: modified, Continuation: "native",
		}})
	}
	return sessions, warnings, ctx.Err()
}

func antigravityHistoryWorkingDirectory(path string) (string, error) {
	raw, err := os.ReadFile(strings.TrimSuffix(path, ".db") + ".meta")
	if err != nil {
		return "", err
	}
	var meta agenthistory.Object
	err = json.Unmarshal(raw, &meta)
	return meta.Text("cwd"), err
}

func readAntigravityHistory(ctx context.Context, source nativeSession) (importTranscript, error) {
	cwd, err := antigravityHistoryWorkingDirectory(source.path)
	if err != nil {
		return importTranscript{}, err
	}
	if cwd != source.CWD {
		return importTranscript{}, protocol.Reject("session-not-found", "Antigravity 会话记录已变更，请重新读取")
	}
	return antigravityHistorySteps(ctx, source.path, source.UpdatedAt, false)
}

func antigravityHistorySteps(ctx context.Context, file string, modified int64, summary bool) (importTranscript, error) {
	db, err := agenthistory.OpenDatabase(file)
	if err != nil {
		return importTranscript{}, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return importTranscript{}, err
	}
	defer tx.Rollback()
	var table bool
	err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'steps')").Scan(&table)
	if err != nil || !table {
		return importTranscript{}, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT idx, step_payload FROM steps ORDER BY idx")
	if err != nil {
		return importTranscript{}, err
	}
	defer rows.Close()
	reader := &historyProtoReader{}
	b := transcriptBuilder{positions: map[string]int{}}
	for rows.Next() {
		var idx int64
		var data any
		if err := rows.Scan(&idx, &data); err != nil {
			return importTranscript{}, err
		}
		payload, ok := data.([]byte)
		if !ok {
			continue
		}
		step := reader.decode(payload)
		meta := reader.decode(step.bytes(5))
		at := modified
		if timestamp := meta.bytes(1); timestamp != nil {
			stamp := reader.decode(timestamp)
			at = stamp.integer(1, 0)*1000 + stamp.integer(2, 0)/1_000_000
		}
		id := strconv.FormatInt(idx, 10)
		if userPayload := step.bytes(19); userPayload != nil {
			user := reader.decode(userPayload)
			var pieces strings.Builder
			for _, part := range user.repeated(3) {
				pieces.WriteString(reader.decode(part).text(1))
			}
			b.user(id, agenthistory.FirstText(user.text(1), pieces.String(), user.text(2)), at, nil)
			if summary && len(b.transcript.messages) > 0 {
				break
			}
		}
		if summary {
			continue
		}
		if responsePayload := step.bytes(20); responsePayload != nil {
			response := reader.decode(responsePayload)
			b.assistant(id, response.text(1), at, false)
			b.assistant(id, response.text(3), at, true)
			for _, data := range response.repeated(7) {
				call := reader.decode(data)
				b.tool(call.text(1), call.text(2), agenthistory.EmbeddedJSON(encodeJSON(call.text(3))), nil, "interrupted", at)
			}
		}
		projectAntigravityTools(&b, reader, step, meta, id, at)
		if reader.err != nil {
			return importTranscript{}, fmt.Errorf("decode Antigravity step %s: %w", id, reader.err)
		}
	}
	if reader.err != nil {
		return importTranscript{}, reader.err
	}
	b.finish("completed")
	return b.transcript, rows.Err()
}

var antigravityHistoryTools = []struct {
	number protowire.Number
	name   string
}{
	{13, "grep_search"}, {14, "view_file"}, {15, "list_directory"}, {23, "write_to_file"},
	{28, "run_command"}, {40, "read_url_content"}, {42, "search_web"}, {47, "mcp"},
	{98, "file_change"}, {116, "agency_tool_call"}, {154, "ask_question"},
}

func projectAntigravityTools(b *transcriptBuilder, reader *historyProtoReader, step, meta historyProto, id string, at int64) {
	call := reader.decode(meta.bytes(4))
	for _, field := range antigravityHistoryTools {
		wire := step.bytes(field.number)
		if wire == nil {
			continue
		}
		payload := reader.decode(wire)
		callID, name := agenthistory.FirstText(call.text(1), id), agenthistory.FirstText(call.text(2), field.name)
		input := encodeJSON(payload.preview())
		if call != nil {
			input = agenthistory.EmbeddedJSON(encodeJSON(call.text(3)))
		}
		output := encodeJSON(payload.preview())
		failed := step.integer(4, 0) == 7
		switch field.number {
		case 28:
			input = encodeJSON(map[string]string{"command": agenthistory.FirstText(payload.text(23), payload.text(1))})
			text := joinedHistoryText(payload.text(4), payload.text(5))
			if combined := payload.bytes(21); combined != nil {
				result := reader.decode(combined)
				text = agenthistory.FirstText(result.text(1), result.text(2))
			}
			output = encodeJSON(text)
			failed = failed || payload.integer(6, 0) != 0
		case 14:
			input = encodeJSON(map[string]string{"path": payload.text(1)})
			output = encodeJSON(payload.text(4))
		case 47:
			if nested := payload.bytes(2); nested != nil {
				input = agenthistory.EmbeddedJSON(encodeJSON(reader.decode(nested).text(3)))
			}
			output = encodeJSON(payload.text(3))
			failed = failed || payload.integer(7, 0) == 1
		case 116:
			var results []json.RawMessage
			for _, value := range payload.repeated(4) {
				any := reader.decode(value)
				typeURL := any.text(1)
				if (typeURL == "antigravity.localharness.ToolResponse" || strings.HasSuffix(typeURL, "/antigravity.localharness.ToolResponse")) && any.bytes(2) != nil {
					results = append(results, agenthistory.EmbeddedJSON(encodeJSON(reader.decode(any.bytes(2)).text(2))))
				} else {
					results = append(results, encodeJSON(any.preview()))
				}
			}
			output = encodeJSON(results)
		}
		status := "done"
		if failed {
			status = "failed"
		}
		b.tool(callID, name, input, printableTranscriptValue(output), status, at)
	}
}
