package core

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"

	"helico/internal/agenthistory"
	"helico/internal/attachments"
	"helico/internal/protocol"
)

func (s *Server) cursorCLIHistoryRoot() string {
	if configured := os.Getenv("CURSOR_CONFIG_DIR"); configured != "" {
		return configured
	}
	if config := os.Getenv("XDG_CONFIG_HOME"); config != "" {
		return filepath.Join(config, "cursor")
	}
	return filepath.Join(s.home, ".cursor")
}

func (s *Server) scanCursorHistory(ctx context.Context, cutoff int64, target string) ([]nativeSession, []map[string]string, error) {
	var sessions []nativeSession
	var warnings []map[string]string
	warn := func(message string) {
		if len(warnings) < 50 {
			warnings = append(warnings, map[string]string{"agent": "cursor", "message": message})
		}
	}
	if target == "" {
		desktop, err := s.scanCursorDesktopHistory(ctx, cutoff)
		if err == nil {
			sessions = append(sessions, desktop...)
		} else {
			warn("无法读取 Cursor 桌面历史，请检查权限及数据库版本。")
		}
	}
	for _, kind := range []string{"chats", "acp-sessions"} {
		root, err := filepath.Abs(filepath.Join(s.cursorCLIHistoryRoot(), kind))
		if err != nil {
			return nil, nil, err
		}
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		err = filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
			if err != nil {
				if file != root || !errors.Is(err, os.ErrNotExist) {
					warn("无法读取 Cursor CLI 历史：" + file)
				}
				return nil
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if entry.IsDir() {
				relative, err := filepath.Rel(root, file)
				if err != nil || strings.Count(relative, string(filepath.Separator)) >= 2 {
					return fs.SkipDir
				}
				return nil
			}
			id := filepath.Base(filepath.Dir(file))
			if entry.Name() != "store.db" || !entry.Type().IsRegular() || !validExternalSessionID(id) || target != "" && target != id {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return nil
			}
			modified := agenthistory.Modified(file, info)
			if modified < cutoff {
				return nil
			}
			source, _, err := s.readCursorCLIHistory(ctx, file, modified, true)
			if err != nil {
				warn("无法读取 Cursor CLI 会话：" + file)
				return ctx.Err()
			}
			if source.CWD != "" && source.FirstPrompt != "" {
				sessions = append(sessions, source)
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	slices.SortStableFunc(sessions, func(a, b nativeSession) int {
		switch {
		case a.UpdatedAt > b.UpdatedAt:
			return -1
		case a.UpdatedAt < b.UpdatedAt:
			return 1
		default:
			return strings.Compare(a.path, b.path)
		}
	})
	return sessions, warnings, ctx.Err()
}

type cursorHistoryStore struct {
	ctx context.Context
	tx  *sql.Tx
	historyProtoReader
}

func (store *cursorHistoryStore) blob(id []byte) []byte {
	if len(id) == 0 || store.err != nil {
		return nil
	}
	var raw any
	err := store.tx.QueryRowContext(store.ctx, "SELECT data FROM blobs WHERE id = ?", hex.EncodeToString(id)).Scan(&raw)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			store.err = err
		}
		return nil
	}
	data, _ := raw.([]byte)
	return data
}

func (store *cursorHistoryStore) resolve(ref []byte) historyProto {
	payload := store.blob(ref)
	if payload == nil {
		payload = ref
	}
	return store.decode(payload)
}

func (store *cursorHistoryStore) metadata() agenthistory.Object {
	var raw []byte
	if err := store.tx.QueryRowContext(store.ctx, "SELECT value FROM meta WHERE key = '0'").Scan(&raw); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			store.err = err
		}
		return nil
	}
	if decoded, err := hex.DecodeString(string(raw)); err == nil {
		raw = decoded
	}
	return agenthistory.ParseObject(string(raw))
}

func (s *Server) readCursorCLIHistory(ctx context.Context, file string, modified int64, summary bool) (nativeSession, importTranscript, error) {
	db, err := agenthistory.OpenDatabase(file)
	if err != nil {
		return nativeSession{}, importTranscript{}, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nativeSession{}, importTranscript{}, err
	}
	defer tx.Rollback()
	history := &cursorHistoryStore{ctx: ctx, tx: tx}
	meta := history.metadata()
	rootID, err := hex.DecodeString(meta.Text("latestRootBlobId"))
	if historyTruthy(meta["subagentInfo"]) || err != nil || len(rootID) == 0 {
		return nativeSession{}, importTranscript{}, history.err
	}
	rootPayload := history.blob(rootID)
	if rootPayload == nil {
		return nativeSession{}, importTranscript{}, errors.Join(errors.New("Cursor history root blob is missing"), history.err)
	}
	root := history.decode(rootPayload)
	sidecar, _ := os.ReadFile(filepath.Join(filepath.Dir(file), "meta.json"))
	side := agenthistory.ParseObject(string(sidecar))
	cwd := agenthistory.FirstText(side.Text("cwd"), history.decode(root.bytes(21)).text(1))
	if cwd == "" {
		uris := root.repeated(9)
		if len(uris) > 0 {
			cwd = historyFileURI(string(uris[len(uris)-1]))
		}
	}
	started := agenthistory.ParseTime(meta["createdAt"], root.integer(26, modified))
	var prompt string
	b := transcriptBuilder{positions: map[string]int{}}
	timings := root.repeated(14)
	for index, ref := range root.repeated(8) {
		if err := ctx.Err(); err != nil {
			return nativeSession{}, importTranscript{}, err
		}
		id := hex.EncodeToString(ref)
		turn := history.resolve(ref)
		at := started
		if index < len(timings) {
			at = history.decode(timings[index]).integer(2, started)
		}
		if agentTurn := turn.bytes(1); agentTurn != nil {
			s.projectCursorCLITurn(ctx, history, &b, id, history.decode(agentTurn), at, summary)
		} else if shellTurn := turn.bytes(2); shellTurn != nil {
			projectCursorCLIShell(history, &b, id, history.decode(shellTurn), at, summary)
		}
		if summary && len(b.transcript.messages) > 0 {
			break
		}
	}
	if history.err != nil {
		return nativeSession{}, importTranscript{}, history.err
	}
	b.finish("completed")
	if len(b.transcript.messages) > 0 {
		prompt = agenthistory.FirstText(b.transcript.messages[0].Text, "[图片]")
	}
	id := filepath.Base(filepath.Dir(file))
	return nativeSession{path: file, resumeID: id, named: meta.Text("name") != "", clockless: len(timings) == 0, externalSession: externalSession{
		Agent: "cursor", SessionID: id, CWD: cwd, Title: agenthistory.FirstText(meta.Text("name"), side.Text("title"), transcriptTitle(prompt, 80)),
		FirstPrompt: transcriptTitle(prompt, 200), StartedAt: started, UpdatedAt: modified, Source: "cli", Continuation: "native",
	}}, b.transcript, nil
}

func (s *Server) projectCursorCLITurn(ctx context.Context, history *cursorHistoryStore, b *transcriptBuilder, id string, turn historyProto, at int64, summary bool) {
	if ref := turn.bytes(1); ref != nil {
		user := history.resolve(ref)
		text := user.text(1)
		if text == "" {
			text = agenthistory.FirstText(strings.ToValidUTF8(string(history.blob(user.bytes(18))), "�"), user.text(8))
		}
		var images []chatImage
		for _, part := range user.repeated(3) {
			image := history.decode(history.decode(part).bytes(1))
			if info := history.blob(image.bytes(1)); len(info) > 0 {
				if summary {
					text = agenthistory.FirstText(text, "[图片]")
				} else if len(info) <= attachments.MaxBytes {
					if kept, err := s.attachments.Put(ctx, info, false); err == nil {
						images = append(images, chatImage{ID: kept.ID, Width: kept.Width, Height: kept.Height})
					} else {
						b.notice("image:"+hex.EncodeToString(image.bytes(1)), "导入的图片无法读取，原消息的文字已保留。", at)
					}
				}
			}
		}
		b.user(id, text, at, images)
	}
	if summary {
		return
	}
	for index, ref := range turn.repeated(2) {
		step := history.resolve(ref)
		refID := id + ":" + agenthistory.FirstText(hex.EncodeToString(ref), strconv.Itoa(index))
		b.assistant(refID, history.decode(step.bytes(1)).text(1), at, false)
		b.assistant(refID, history.decode(step.bytes(3)).text(1), at, true)
		if tool := step.bytes(2); tool != nil {
			projectCursorCLITool(history, b, refID, history.decode(tool), at)
		}
	}
}

func projectCursorCLIShell(history *cursorHistoryStore, b *transcriptBuilder, id string, shell historyProto, at int64, summary bool) {
	command := history.resolve(shell.bytes(1)).text(1)
	if command == "" {
		return
	}
	b.user(id, "! "+command, at, nil)
	if summary {
		return
	}
	var output *string
	status := "interrupted"
	if ref := shell.bytes(2); ref != nil {
		result := history.resolve(ref)
		output = new(joinedHistoryText(result.text(1), result.text(2)))
		status = "done"
		if result.integer(3, 0) != 0 {
			status = "failed"
		}
	}
	b.tool("shell:"+id, "shell", encodeJSON(map[string]string{"command": command}), output, status, at)
}

var cursorCLIHistoryTools = map[protowire.Number]string{
	1: "shell", 3: "delete", 4: "glob", 5: "grep", 8: "read", 9: "update_todos", 10: "read_todos",
	12: "edit", 13: "ls", 14: "read_lints", 15: "mcp", 16: "sem_search", 17: "create_plan",
	18: "web_search", 19: "task", 20: "list_mcp_resources", 21: "read_mcp_resource", 23: "ask_question",
	24: "fetch", 25: "switch_mode", 28: "generate_image", 61: "pi_read", 62: "pi_bash", 63: "pi_edit", 64: "pi_write",
}

func projectCursorCLITool(history *cursorHistoryStore, b *transcriptBuilder, fallbackID string, payload historyProto, at int64) {
	index := slices.IndexFunc(payload, func(field historyProtoField) bool { return field.number != 57 && field.bytes != nil })
	if index < 0 {
		return
	}
	field := payload[index]
	variant := history.decode(field.bytes)
	args := history.decode(variant.bytes(1))
	id, name := agenthistory.FirstText(payload.text(57), fallbackID), cursorCLIHistoryTools[field.number]
	if name == "" {
		name = fmt.Sprintf("cursor_tool_%d", field.number)
		b.notice("cursor-tool-format", "部分 Cursor 工具使用通用字段预览，原始字段可能无法完整还原。", at)
	}
	input := args.preview()
	var output any
	status := "interrupted"
	resultWire := variant.bytes(2)
	result := history.decode(resultWire)
	if resultWire != nil {
		output, status = result.preview(), "done"
		if result.bytes(2) != nil {
			status = "failed"
		}
	}
	switch field.number {
	case 1, 62:
		input = map[string]any{"command": args.text(1), "cwd": args.text(2)}
		if resultWire != nil {
			success, failure := result.bytes(1), result.bytes(2)
			content, primary := success, protowire.Number(10)
			if content == nil {
				content, primary = failure, 9
			}
			body := history.decode(content)
			if body != nil {
				output = agenthistory.FirstText(body.text(primary), joinedHistoryText(body.text(5), body.text(6)))
			}
			if content == nil || failure != nil || body.integer(3, 0) != 0 {
				status = "failed"
			}
		}
	case 3, 8, 12, 13, 61, 63, 64:
		input["path"] = args.text(1)
		if resultWire != nil {
			if result.bytes(1) == nil {
				status = "failed"
				break
			}
			body := history.decode(result.bytes(1))
			if field.number == 12 {
				if text := agenthistory.FirstText(body.text(5), body.text(8)); text != "" {
					output = text
				} else {
					output = body.preview()
				}
			} else if body.text(1) != "" {
				output = body.text(1)
			} else if content := body.bytes(10); content != nil {
				if stored := history.blob(content); stored != nil {
					content = stored
				}
				output = strings.ToValidUTF8(string(content), "�")
			} else {
				output = body.preview()
			}
		}
	}
	b.tool(id, name, encodeJSON(input), printableTranscriptValue(encodeJSON(output)), status, at)
}

func (s *Server) readCursorHistory(ctx context.Context, source nativeSession) (importTranscript, error) {
	if source.Source == "desktop" {
		return s.readCursorDesktopHistory(ctx, source)
	}
	current, transcript, err := s.readCursorCLIHistory(ctx, source.path, source.UpdatedAt, false)
	if err != nil {
		return importTranscript{}, err
	}
	if current.SessionID != source.SessionID || current.CWD != source.CWD {
		return importTranscript{}, protocol.Reject("session-not-found", "Cursor CLI 会话记录已变更，请重新读取")
	}
	return transcript, nil
}
