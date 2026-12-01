package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"helico/internal/agenthistory"
	"helico/internal/protocol"
)

func (s *Server) cursorDesktopHistoryRoot() string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(s.home, "Library", "Application Support", "Cursor", "User")
	case "windows":
		roaming := agenthistory.FirstText(os.Getenv("APPDATA"), filepath.Join(s.home, "AppData", "Roaming"))
		return filepath.Join(roaming, "Cursor", "User")
	default:
		config := agenthistory.FirstText(os.Getenv("XDG_CONFIG_HOME"), filepath.Join(s.home, ".config"))
		return filepath.Join(config, "Cursor", "User")
	}
}

func historyFileURI(value string) string {
	if !strings.HasPrefix(value, "file:") {
		return value
	}
	uri, err := url.Parse(value)
	if err != nil || uri.Scheme != "file" || uri.Opaque != "" || uri.User != nil || uri.Path == "" {
		return ""
	}
	path := uri.Path
	if runtime.GOOS == "windows" {
		if uri.Host != "" && !strings.EqualFold(uri.Host, "localhost") {
			path = "//" + uri.Host + path
		} else if len(path) > 2 && path[0] == '/' && path[2] == ':' {
			path = path[1:]
		}
	} else if uri.Host != "" && !strings.EqualFold(uri.Host, "localhost") {
		return ""
	}
	return filepath.FromSlash(path)
}

func cursorHistoryDirectory(raw json.RawMessage) string {
	var path string
	if json.Unmarshal(raw, &path) == nil {
		return historyFileURI(path)
	}
	var object agenthistory.Object
	_ = json.Unmarshal(raw, &object)
	return historyFileURI(agenthistory.FirstText(object.Text("fsPath"), object.Text("path")))
}

func cursorDesktopHistoryCWD(head, state agenthistory.Object, fallback string) string {
	for _, current := range []agenthistory.Object{head, state} {
		if value := cursorHistoryDirectory(current.Fields("workspaceIdentifier")["uri"]); value != "" {
			return value
		}
	}
	for _, current := range []agenthistory.Object{head, state} {
		if value := cursorHistoryDirectory(current.Fields("agentLocation").Fields("environment")["uri"]); value != "" {
			return value
		}
	}
	for _, current := range []agenthistory.Object{head, state} {
		if repos := current.List("trackedGitRepos"); len(repos) > 0 && repos[0].Text("repoPath") != "" {
			return repos[0].Text("repoPath")
		}
	}
	return fallback
}

func cursorDesktopHistoryWorkspaces(root string) map[string]string {
	workspaces := map[string]string{}
	entries, _ := os.ReadDir(filepath.Join(root, "workspaceStorage"))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		file := filepath.Join(root, "workspaceStorage", entry.Name(), "workspace.json")
		raw, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var workspace agenthistory.Object
		if json.Unmarshal(raw, &workspace) == nil {
			workspaces[entry.Name()] = cursorHistoryDirectory(workspace["folder"])
		}
	}
	return workspaces
}

func cursorDesktopHistoryCell(ctx context.Context, tx *sql.Tx, key string) (agenthistory.Object, error) {
	rows, err := agenthistory.Rows(ctx, tx, "SELECT value FROM cursorDiskKV WHERE key = ?", key)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return agenthistory.ParseObject(rows[0].Text("value")), nil
}

func cursorDesktopHistoryHeaders(ctx context.Context, tx *sql.Tx, id string) ([]agenthistory.Object, error) {
	var kv, indexed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='cursorDiskKV'),
		EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='composerHeaders')`).Scan(&kv, &indexed)
	if err != nil {
		return nil, err
	}
	if !kv {
		return nil, errors.New("unsupported Cursor desktop database")
	}
	if indexed {
		if id != "" {
			return agenthistory.Rows(ctx, tx, "SELECT * FROM composerHeaders WHERE composerId = ?", id)
		}
		return agenthistory.Rows(ctx, tx, "SELECT * FROM composerHeaders ORDER BY lastUpdatedAt DESC")
	}
	if id != "" {
		return agenthistory.Rows(ctx, tx, "SELECT key, value FROM cursorDiskKV WHERE key = ?", "composerData:"+id)
	}
	return agenthistory.Rows(ctx, tx, "SELECT key, value FROM cursorDiskKV WHERE key GLOB 'composerData:*'")
}

func cursorDesktopHistoryHidden(row, head, state agenthistory.Object) bool {
	return historyTruthy(row["isSubagent"]) || historyTruthy(head["isSubagent"]) || historyTruthy(head["isDraft"]) ||
		historyTruthy(row["isArchived"]) || historyTruthy(head["isArchived"]) || historyTruthy(state["isArchived"])
}

func cursorDesktopHistoryFirst(ctx context.Context, tx *sql.Tx, id string, state agenthistory.Object) (agenthistory.Object, error) {
	for _, entry := range state.List("fullConversationHeadersOnly") {
		if string(entry["type"]) == "1" && entry.Text("bubbleId") != "" {
			return cursorDesktopHistoryCell(ctx, tx, "bubbleId:"+id+":"+entry.Text("bubbleId"))
		}
	}
	rows, err := agenthistory.Rows(ctx, tx, `SELECT value FROM cursorDiskKV WHERE key >= ? AND key < ?
		AND json_valid(CAST(value AS TEXT)) AND json_extract(CAST(value AS TEXT), '$.type') = 1 ORDER BY rowid LIMIT 1`, "bubbleId:"+id+":", "bubbleId:"+id+";")
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return agenthistory.ParseObject(rows[0].Text("value")), nil
}

func cursorDesktopHistoryTime(key string, fallback int64, sources ...agenthistory.Object) int64 {
	for _, source := range sources {
		if when := agenthistory.ParseTime(source[key], -1); when != -1 {
			return when
		}
	}
	return fallback
}

func (s *Server) scanCursorDesktopHistory(ctx context.Context, cutoff int64) ([]nativeSession, error) {
	root := s.cursorDesktopHistoryRoot()
	file, err := filepath.Abs(filepath.Join(root, "globalStorage", "state.vscdb"))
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
	headers, err := cursorDesktopHistoryHeaders(ctx, tx, "")
	if err != nil {
		return nil, err
	}
	workspaces := cursorDesktopHistoryWorkspaces(root)
	var found []nativeSession
	for _, row := range headers {
		id := agenthistory.FirstText(row.Text("composerId"), strings.TrimPrefix(row.Text("key"), "composerData:"))
		if id == "" || !validExternalSessionID("desktop:"+id) || id == "empty-state-draft" {
			continue
		}
		head := agenthistory.ParseObject(row.Text("value"))
		if cursorDesktopHistoryHidden(row, head, nil) {
			continue
		}
		state, err := cursorDesktopHistoryCell(ctx, tx, "composerData:"+id)
		if err != nil {
			return nil, err
		}
		if cursorDesktopHistoryHidden(row, head, state) {
			continue
		}
		cwd := cursorDesktopHistoryCWD(head, state, workspaces[row.Text("workspaceId")])
		if cwd == "" {
			continue
		}
		first, err := cursorDesktopHistoryFirst(ctx, tx, id, state)
		if err != nil {
			return nil, err
		}
		prompt := first.Text("text")
		if prompt == "" && len(first.List("images")) > 0 {
			prompt = "[图片]"
		}
		if prompt == "" {
			continue
		}
		timestamp := agenthistory.ParseTime(first["createdAt"], 0)
		modified := cursorDesktopHistoryTime("lastUpdatedAt", timestamp, row, head, state)
		if modified < cutoff {
			continue
		}
		name := agenthistory.FirstText(head.Text("name"), state.Text("name"))
		found = append(found, nativeSession{path: file, named: name != "", externalSession: externalSession{
			Agent: "cursor", SessionID: "desktop:" + id, Source: "desktop", CWD: cwd,
			Title: agenthistory.FirstText(name, transcriptTitle(prompt, 80)), FirstPrompt: transcriptTitle(prompt, 200),
			StartedAt: cursorDesktopHistoryTime("createdAt", timestamp, row, head, state), UpdatedAt: modified, Continuation: "handoff",
		}})
	}
	return found, nil
}

func (s *Server) readCursorDesktopHistory(ctx context.Context, source nativeSession) (importTranscript, error) {
	id, ok := strings.CutPrefix(source.SessionID, "desktop:")
	if !ok || id == "" {
		return importTranscript{}, protocol.Reject("session-not-found", "找不到这个 Cursor 桌面会话")
	}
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
	headers, err := cursorDesktopHistoryHeaders(ctx, tx, id)
	if err != nil {
		return importTranscript{}, err
	}
	state, err := cursorDesktopHistoryCell(ctx, tx, "composerData:"+id)
	if err != nil {
		return importTranscript{}, err
	}
	if len(headers) == 0 {
		return importTranscript{}, protocol.Reject("session-not-found", "Cursor 桌面会话已变更或归档")
	}
	row := headers[0]
	head := agenthistory.ParseObject(row.Text("value"))
	workspace := cursorDesktopHistoryWorkspaces(filepath.Dir(filepath.Dir(source.path)))[row.Text("workspaceId")]
	if cursorDesktopHistoryHidden(row, head, state) || cursorDesktopHistoryCWD(head, state, workspace) != source.CWD {
		return importTranscript{}, protocol.Reject("session-not-found", "Cursor 桌面会话已变更或归档")
	}
	rows, err := agenthistory.Rows(ctx, tx, `SELECT key, value FROM cursorDiskKV WHERE key >= ? AND key < ? ORDER BY rowid`, "bubbleId:"+id+":", "bubbleId:"+id+";")
	if err != nil {
		return importTranscript{}, err
	}
	byID := make(map[string]agenthistory.Object, len(rows))
	var order []string
	for _, row := range rows {
		ref := strings.TrimPrefix(row.Text("key"), "bubbleId:"+id+":")
		order = append(order, ref)
		byID[ref] = agenthistory.ParseObject(row.Text("value"))
	}
	var storedOrder []string
	for _, header := range state.List("fullConversationHeadersOnly") {
		if ref := header.Text("bubbleId"); ref != "" {
			storedOrder = append(storedOrder, ref)
		}
	}
	if len(storedOrder) > 0 {
		order = storedOrder
	}
	b := transcriptBuilder{positions: map[string]int{}}
	for _, ref := range order {
		row := byID[ref]
		at := agenthistory.ParseTime(row["createdAt"], agenthistory.ParseTime(state["createdAt"], 0))
		switch string(row["type"]) {
		case "1":
			parts := row.List("images")
			for _, part := range parts {
				if part != nil {
					part["type"] = encodeJSON("image")
				}
			}
			images := s.importImages(ctx, &b, encodeJSON(parts), source.CWD, at)
			text := row.Text("text")
			if text == "" && len(parts) > 0 {
				text = "[图片]"
			}
			b.user(ref, text, at, images)
		case "2":
			b.assistant(ref, row.Text("text"), at, false)
			b.assistant(ref, row.Fields("thinking").Text("text"), at, true)
			tool := row.Fields("toolFormerData")
			if tool.Text("name") != "" || tool.Text("toolCallId") != "" {
				name := agenthistory.FirstText(tool.Text("name"), "cursor_tool_"+agenthistory.FirstText(tool.Text("tool"), string(tool["tool"])))
				b.tool(agenthistory.FirstText(tool.Text("toolCallId"), ref), name, agenthistory.EmbeddedJSON(tool["params"]),
					printableTranscriptValue(tool["result"]), historyToolStatus(tool.Text("status"), nil), at)
			}
		}
	}
	b.finish("completed")
	return b.transcript, nil
}
