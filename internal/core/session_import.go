package core

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/agenthistory"
	"helico/internal/fileops"
	"helico/internal/protocol"
	"helico/internal/store"
)

type externalSession struct {
	Agent          string  `json:"agent"`
	SessionID      string  `json:"sessionId"`
	Source         string  `json:"source,omitempty"`
	CWD            string  `json:"cwd"`
	Title          string  `json:"title"`
	FirstPrompt    string  `json:"firstPrompt"`
	StartedAt      int64   `json:"startedAt"`
	UpdatedAt      int64   `json:"updatedAt"`
	Status         string  `json:"status"`
	ConversationID *string `json:"conversationId"`
	Continuation   string  `json:"continuation"`
	Problem        *string `json:"problem"`
}

type nativeSession struct {
	externalSession
	path, resumeID string
	named          bool
	clockless      bool
}

func validExternalSessionID(id string) bool {
	return id != "" && textLength(id) <= 200 && !strings.Contains(id, "..") &&
		!strings.ContainsAny(id, "/\\") && strings.IndexFunc(id, func(r rune) bool { return r < 32 }) < 0
}

func transcriptTitle(prompt string, limit int) string {
	line, _, _ := strings.Cut(strings.TrimSpace(prompt), "\n")
	return protocol.ClipText(strings.TrimSpace(line), limit)
}

func insideSessionDirectory(path, root string) bool {
	relative, err := filepath.Rel(root, path)
	return filepath.IsAbs(path) && err == nil && filepath.IsLocal(relative)
}

func (s *Server) scanPiSessions(ctx context.Context, cutoff int64) ([]nativeSession, []map[string]string, error) {
	root, err := filepath.Abs(s.piSessionsRoot())
	if err != nil {
		return nil, nil, err
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	var sessions []nativeSession
	warnings := []map[string]string{}
	warn := func(message string) {
		if len(warnings) < 50 {
			warnings = append(warnings, map[string]string{"agent": "pi", "message": message})
		}
	}
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if path == root && errors.Is(err, os.ErrNotExist) {
				return nil
			}
			warn("无法读取会话记录：" + path)
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			rel, err := filepath.Rel(root, path)
			if err != nil || entry.Name() == "subagents" && path != root ||
				strings.Count(rel, string(filepath.Separator)) >= 5 {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 || filepath.Ext(path) != ".jsonl" {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		modified := info.ModTime().UnixMilli()
		if cutoff != 0 && modified < cutoff {
			return nil
		}
		history, err := readPiHistory(ctx, path, true)
		if err != nil {
			warn("无法读取会话记录：" + path)
			return ctx.Err()
		}
		id, cwd := history.header.ID, history.header.CWD
		if !validExternalSessionID(id) || cwd == "" {
			return nil
		}
		prompt, found := history.firstPrompt()
		if !found {
			return nil
		}
		session := nativeSession{path: path, resumeID: path, named: history.name != "", externalSession: externalSession{
			Agent: "pi", SessionID: id, CWD: cwd, Title: history.name, FirstPrompt: transcriptTitle(prompt, 200),
			StartedAt: agenthistory.ParseTime(history.header.Timestamp, modified), UpdatedAt: modified, Continuation: "native",
		}}
		if session.Title == "" {
			session.Title = transcriptTitle(prompt, 80)
		}
		if !filepath.IsAbs(cwd) || !fileops.IsDirectory(cwd) {
			session.Problem = new("missing-cwd")
		}
		sessions = append(sessions, session)
		return nil
	})
	return sessions, warnings, err
}

type nativeSessionRef struct{ Agent, SessionID string }

var sessionImportAgents = []string{"pi", "codex", "claude", "kimi", "gemini", "dsh", "opencode", "codebuddy", "zcode", "antigravity", "cursor"}

func (s *Server) discoverImportSource(ctx context.Context, agent string, cutoff int64, target string) ([]nativeSession, []map[string]string, error) {
	var found []nativeSession
	var err error
	switch agent {
	case "pi":
		return s.scanPiSessions(ctx, cutoff)
	case "antigravity":
		return s.scanAntigravityHistory(ctx, cutoff, target)
	case "cursor":
		return s.scanCursorHistory(ctx, cutoff, target)
	case "opencode":
		found, err = s.scanOpenCodeHistory(ctx, cutoff, target)
	case "zcode":
		found, err = s.scanZCodeHistory(ctx, cutoff, target)
	default:
		return s.scanCLIHistory(ctx, agent, cutoff, target)
	}
	return found, nil, err
}

func (s *Server) scanImportSources(ctx context.Context, agents []string, cutoff int64) ([]nativeSession, map[nativeSessionRef]store.SessionImport, []map[string]string, error) {
	var sessions []nativeSession
	imports := map[nativeSessionRef]store.SessionImport{}
	warnings := []map[string]string{}
	for _, agent := range agents {
		if !slices.Contains(sessionImportAgents, agent) {
			continue
		}
		found, notices, err := s.discoverImportSource(ctx, agent, cutoff, "")
		warnings = append(warnings, notices...)
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, nil, ctx.Err()
			}
			log.Printf("Scan %s session history: %v", agent, err)
			warnings = append(warnings, map[string]string{"agent": agent, "message": "无法读取会话来源，请检查文件权限、数据库占用或版本兼容性。"})
			continue
		}
		imported, owned, err := s.db.SessionImports(ctx, agent)
		if err != nil {
			return nil, nil, nil, err
		}
		for id, record := range imported {
			imports[nativeSessionRef{agent, id}] = record
		}
		for _, source := range found {
			if _, known := imported[source.SessionID]; !known && (owned[source.resumeID] ||
				slices.ContainsFunc([]string{s.dataHome, os.TempDir(), "/tmp", "/private/tmp"}, func(root string) bool {
					return insideSessionDirectory(source.CWD, root)
				})) {
				continue
			}
			if !filepath.IsAbs(source.CWD) || !fileops.IsDirectory(source.CWD) {
				source.Problem = new("missing-cwd")
			}
			sessions = append(sessions, source)
		}
	}
	slices.SortStableFunc(sessions, func(a, b nativeSession) int {
		if a.UpdatedAt != b.UpdatedAt {
			if a.UpdatedAt > b.UpdatedAt {
				return -1
			}
			return 1
		}
		return strings.Compare(a.path, b.path)
	})
	seen := map[nativeSessionRef]bool{}
	sessions = slices.DeleteFunc(sessions, func(source nativeSession) bool {
		ref := nativeSessionRef{source.Agent, source.SessionID}
		already := seen[ref]
		seen[ref] = true
		return already
	})
	return sessions, imports, warnings, nil
}

func (s *Server) sessionImportCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var input struct {
		Sessions []nativeSessionRef
	}
	if _, err := object(raw); err != nil || json.Unmarshal(raw, &input) != nil {
		return nil, invalid("expected session import parameters")
	}
	if method == "sessionImports.import" && (len(input.Sessions) == 0 || len(input.Sessions) > 100) {
		return nil, invalid("expected 1 to 100 session references")
	}
	for _, ref := range input.Sessions {
		if !slices.Contains(agentKinds, ref.Agent) || !validExternalSessionID(ref.SessionID) {
			return nil, invalid("not a session id")
		}
	}
	s.sessionImportMu.Lock()
	defer s.sessionImportMu.Unlock()
	var cutoff int64
	agents := sessionImportAgents
	if method == "sessionImports.list" {
		cutoff = time.Now().Add(-30 * 24 * time.Hour).UnixMilli()
	} else {
		agents = nil
		for _, ref := range input.Sessions {
			if !slices.Contains(agents, ref.Agent) {
				agents = append(agents, ref.Agent)
			}
		}
	}
	sessions, imported, warnings, err := s.scanImportSources(ctx, agents, cutoff)
	if err != nil {
		return nil, err
	}
	if method == "sessionImports.list" {
		visible := []externalSession{}
		for _, source := range sessions {
			if len(visible) >= 500 {
				break
			}
			source.Status = "new"
			if record, found := imported[nativeSessionRef{source.Agent, source.SessionID}]; found {
				source.Status, source.ConversationID = "imported", &record.ConversationID
				if _, launching := s.chatLaunching.Load(record.ConversationID); !launching {
					if err := s.observeImportedSession(ctx, source, &record); err != nil {
						warnings = append(warnings, map[string]string{"agent": source.Agent, "message": "无法核对已导入会话的更新，请稍后重试。"})
					}
				}
				if source.UpdatedAt > record.SourceModifiedAt {
					stages, err := s.db.Stages(ctx, record.ConversationID)
					if err != nil {
						return nil, err
					}
					if !ranImportedSessionHere(stages, source.UpdatedAt) {
						source.Status = "updated"
					}
				}
			}
			visible = append(visible, source.externalSession)
		}
		return map[string]any{"sessions": visible, "warnings": warnings}, nil
	}
	conversations := make([]store.Conversation, 0, len(input.Sessions))
	for _, ref := range input.Sessions {
		index := slices.IndexFunc(sessions, func(source nativeSession) bool { return source.Agent == ref.Agent && source.SessionID == ref.SessionID })
		if index < 0 {
			return nil, protocol.Reject("session-not-found", "找不到这个会话")
		}
		source := sessions[index]
		record := imported[ref]
		conversation, err := s.importNativeSession(ctx, source, record)
		if err != nil {
			return nil, err
		}
		conversations = append(conversations, conversation)
		record, err = s.db.SessionImportForConversation(ctx, conversation.ID, source.Agent)
		if err != nil {
			return nil, err
		}
		imported[ref] = record
	}
	return map[string]any{"conversations": conversations}, nil
}

func ranImportedSessionHere(stages []store.ConversationStage, at int64) bool {
	return slices.ContainsFunc(stages, func(stage store.ConversationStage) bool {
		return stage.SessionID != nil && at >= stage.StartedAt && (stage.EndedAt == nil || at <= *stage.EndedAt+2000)
	})
}

func (s *Server) readNativeTranscript(ctx context.Context, source nativeSession) (importTranscript, error) {
	switch source.Agent {
	case "antigravity":
		return readAntigravityHistory(ctx, source)
	case "cursor":
		return s.readCursorHistory(ctx, source)
	case "opencode":
		return s.readOpenCodeHistory(ctx, source)
	case "zcode":
		return s.readZCodeHistory(ctx, source)
	case "kimi", "gemini", "dsh", "codebuddy":
		history, transcript, err := s.readFileAgentHistory(ctx, source.Agent, source.path, source.UpdatedAt, nil, false)
		if err != nil {
			return importTranscript{}, err
		}
		if history.SessionID != source.SessionID || history.CWD != source.CWD {
			return importTranscript{}, protocol.Reject("session-not-found", "会话记录已变更，请重新读取")
		}
		return transcript, nil
	case "claude":
		lines, err := readClaudeTranscript(ctx, source.path, false)
		if err != nil {
			return importTranscript{}, err
		}
		if summary := summarizeClaudeHistory(source.path, lines, source.UpdatedAt); summary.SessionID != source.SessionID || summary.CWD != source.CWD {
			return importTranscript{}, protocol.Reject("session-not-found", "会话记录已变更，请重新读取")
		}
		return s.projectClaudeHistory(ctx, source, lines), nil
	case "codex":
		meta, lines, err := readCodexTranscript(ctx, source.path, false)
		if err != nil {
			return importTranscript{}, err
		}
		if meta.ID != source.SessionID || meta.CWD != source.CWD {
			return importTranscript{}, protocol.Reject("session-not-found", "会话记录已变更，请重新读取")
		}
		return s.projectCodexHistory(ctx, source, lines), nil
	}
	history, err := readPiHistory(ctx, source.path, false)
	if err != nil {
		return importTranscript{}, err
	}
	if history.header.ID != source.SessionID || history.header.CWD != source.CWD {
		return importTranscript{}, protocol.Reject("session-not-found", "会话记录已变更，请重新读取")
	}
	return s.piTranscript(ctx, history, source.UpdatedAt), nil
}

func importedMessageRef(message store.ChatMessage) string {
	return strings.TrimSuffix(strings.TrimPrefix(message.EventKey, "chat:"), ":"+message.Role)
}

func importedMessageKey(message store.ChatMessage) string {
	return "message:" + importedMessageRef(message) + ":" + message.Role
}

func jsonFingerprint(value any) string {
	return fmt.Sprintf("%x", sha256.Sum256(encodeJSON(value)))
}

func itemFingerprint(item chatItem) string {
	copy := maps.Clone(item)
	for _, key := range []string{"stageId", "revision", "at"} {
		delete(copy, key)
	}
	return jsonFingerprint(copy)
}

func messageFingerprint(message store.ChatMessage) string {
	return jsonFingerprint(map[string]string{"ref": importedMessageRef(message), "role": message.Role, "text": message.Text})
}

func (t importTranscript) manifest() []store.ImportedItem {
	items := make([]store.ImportedItem, 0, len(t.items)+len(t.messages))
	for _, item := range t.items {
		items = append(items, store.ImportedItem{Key: "item:" + item["id"].(string), Fingerprint: itemFingerprint(item)})
	}
	for _, message := range t.messages {
		items = append(items, store.ImportedItem{Key: importedMessageKey(message), Fingerprint: messageFingerprint(message)})
	}
	return items
}

func (s *Server) observeImportedSession(ctx context.Context, source nativeSession, record *store.SessionImport) error {
	current, err := s.db.Conversation(ctx, record.ConversationID)
	if err != nil || current.SessionID != nil {
		return err
	}
	before, err := s.db.ImportObservation(ctx, record.ConversationID)
	if err != nil || before == nil {
		return err
	}
	transcript, err := s.readNativeTranscript(ctx, source)
	if err != nil {
		return err
	}
	old := map[string]string{}
	for _, item := range before {
		old[item.Key] = item.Fingerprint
	}
	changed := slices.DeleteFunc(transcript.manifest(), func(item store.ImportedItem) bool { return old[item.Key] == item.Fingerprint })
	record.SourceModifiedAt = source.UpdatedAt
	return s.db.CompleteImportObservation(ctx, *record, changed)
}

func (s *Server) observeNativeSession(ctx context.Context, conversationID, agent string, resumeID *string, starting bool) {
	if resumeID == nil || *resumeID == "" || agent == "gemini" || !slices.Contains(sessionImportAgents, agent) {
		return
	}
	record, err := s.db.SessionImportForConversation(ctx, conversationID, agent)
	if err == nil && record.SessionID != "" {
		s.sessionImportMu.Lock()
		defer s.sessionImportMu.Unlock()
		err = s.updateNativeObservation(ctx, record, *resumeID, starting)
	}
	if err != nil && ctx.Err() == nil {
		log.Printf("Observe imported %s session: %v", agent, err)
	}
}

func (s *Server) updateNativeObservation(ctx context.Context, record store.SessionImport, resumeID string, starting bool) error {
	var source nativeSession
	if record.Agent == "pi" {
		info, err := os.Stat(resumeID)
		if err != nil {
			return err
		}
		history, err := readPiHistory(ctx, resumeID, true)
		if err != nil {
			return err
		}
		if history.header.ID != record.SessionID {
			return nil
		}
		source = nativeSession{path: resumeID, resumeID: resumeID, externalSession: externalSession{
			Agent: record.Agent, SessionID: record.SessionID, CWD: history.header.CWD, UpdatedAt: info.ModTime().UnixMilli(),
		}}
	} else {
		if record.SessionID != resumeID {
			return nil
		}
		found, _, err := s.discoverImportSource(ctx, record.Agent, 0, record.SessionID)
		if err != nil || len(found) == 0 {
			return err
		}
		source = found[0]
	}
	if err := s.observeImportedSession(ctx, source, &record); err != nil {
		return err
	}
	if !starting {
		return nil
	}
	transcript, err := s.readNativeTranscript(ctx, source)
	if err != nil {
		return err
	}
	return s.db.SaveImportObservation(ctx, record, transcript.manifest())
}

func (s *Server) importNativeSession(ctx context.Context, source nativeSession, record store.SessionImport) (store.Conversation, error) {
	if !filepath.IsAbs(source.CWD) || !fileops.IsDirectory(source.CWD) {
		return store.Conversation{}, protocol.Reject("invalid-workspace", "会话所在的目录已不存在："+source.CWD)
	}
	var created *store.ChatLaunch
	if record.ConversationID == "" {
		record = store.SessionImport{Agent: source.Agent, SessionID: source.SessionID, ConversationID: uuid.NewString()}
		created = &store.ChatLaunch{Title: source.Title, TitleLocked: source.named, CWD: source.CWD, Projects: []string{source.CWD}}
	}
	if _, running := s.chatLaunching.LoadOrStore(record.ConversationID, struct{}{}); running {
		return store.Conversation{}, protocol.Reject("conversation-running", "conversation-running")
	}
	defer s.chatLaunching.Delete(record.ConversationID)
	var previous []store.ConversationStage
	if created == nil {
		current, err := s.db.Conversation(ctx, record.ConversationID)
		if err != nil {
			return current, err
		}
		if current.SessionID != nil {
			return current, protocol.Reject("conversation-running", "conversation-running")
		}
		if err := s.observeImportedSession(ctx, source, &record); err != nil {
			return current, err
		}
		previous, err = s.db.Stages(ctx, record.ConversationID)
		if err != nil {
			return current, err
		}
	}
	transcript, err := s.readNativeTranscript(ctx, source)
	if err != nil {
		return store.Conversation{}, err
	}
	if !slices.ContainsFunc(transcript.items, func(item chatItem) bool { return item["kind"] == "user" }) {
		return store.Conversation{}, protocol.Reject("session-empty", "会话没有可导入的消息")
	}
	known, err := s.db.ImportedItems(ctx, record)
	if err != nil {
		return store.Conversation{}, err
	}
	var seed []store.ImportedItem
	if len(known) == 0 && created == nil {
		seed, err = s.seedImportedManifest(ctx, previous)
		if err != nil {
			return store.Conversation{}, err
		}
		for _, item := range seed {
			known[item.Key] = item
		}
	}
	groups := groupImportedChanges(transcript, known, previous, source.clockless)
	var writes []store.ImportedStage
	notifications := make(map[string][]chatItem, len(groups))
	for _, group := range groups {
		id := group.stageID
		var old []chatItem
		if id != "" {
			index := slices.IndexFunc(previous, func(stage store.ConversationStage) bool { return stage.ID == id })
			if index < 0 {
				return store.Conversation{}, protocol.Reject("stage-not-found", "imported stage is no longer available")
			}
			old, err = s.stageChatItems(ctx, previous[index])
			if err != nil {
				return store.Conversation{}, err
			}
		} else {
			id = uuid.NewString()
		}
		snapshot := mergeImportedChat(id, old, group.transcript.items, transcript.items)
		writes = append(writes, store.ImportedStage{ID: id, Existing: group.stageID != "", Items: encodeJSON(snapshot), Messages: group.transcript.messages})
		notifications[id] = snapshot
		for _, item := range group.transcript.manifest() {
			item.StageID = new(id)
			seed = append(seed, item)
		}
	}
	for _, item := range transcript.items {
		record.ImportedThrough = max(record.ImportedThrough, importNumber(item["at"]))
	}
	record.SourceModifiedAt = source.UpdatedAt
	if err := s.db.ImportSession(ctx, record, created, source.resumeID, writes, seed); err != nil {
		return store.Conversation{}, err
	}
	if len(writes) > 0 {
		for _, stage := range writes {
			s.broadcastChatItems(record.ConversationID, notifications[stage.ID], stage.ID)
		}
		s.broadcastConversation(ctx, record.ConversationID)
	}
	conversation, err := s.db.Conversation(ctx, record.ConversationID)
	return s.conversationView(conversation), err
}

func (s *Server) seedImportedManifest(ctx context.Context, stages []store.ConversationStage) ([]store.ImportedItem, error) {
	var seed []store.ImportedItem
	for _, stage := range stages {
		if stage.SessionID != nil || stage.EndedAt == nil {
			continue
		}
		items, err := s.stageChatItems(ctx, stage)
		if err != nil {
			return nil, err
		}
		messages, err := s.db.StageChatHistory(ctx, stage.ID)
		if err != nil {
			return nil, err
		}
		items = slices.DeleteFunc(items, func(item chatItem) bool { return item["kind"] == "state" })
		for _, item := range (importTranscript{items: items, messages: messages}).manifest() {
			item.StageID = new(stage.ID)
			seed = append(seed, item)
		}
	}
	return seed, nil
}

type importedChanges struct {
	stageID    string
	transcript importTranscript
}

func groupImportedChanges(transcript importTranscript, known map[string]store.ImportedItem, stages []store.ConversationStage, clockless bool) []*importedChanges {
	byStage := map[string]*importedChanges{}
	var groups []*importedChanges
	group := func(key string, at int64, fingerprint string, turnStage string) *importedChanges {
		if old, found := known[key]; found {
			if old.StageID == nil || old.Fingerprint == fingerprint {
				return nil
			}
			turnStage = *old.StageID
		} else if !clockless && ranImportedSessionHere(stages, at) {
			return nil
		}
		if byStage[turnStage] == nil {
			byStage[turnStage] = &importedChanges{stageID: turnStage}
			groups = append(groups, byStage[turnStage])
		}
		return byStage[turnStage]
	}
	turnStage := ""
	for _, item := range transcript.items {
		key := "item:" + item["id"].(string)
		if item["kind"] == "user" {
			turnStage = derefText(known[key].StageID)
		}
		if target := group(key, importNumber(item["at"]), itemFingerprint(item), turnStage); target != nil {
			target.transcript.items = append(target.transcript.items, item)
		}
	}
	for _, message := range transcript.messages {
		turnStage = derefText(known["item:u:"+importedMessageRef(message)].StageID)
		if target := group(importedMessageKey(message), message.CreatedAt, messageFingerprint(message), turnStage); target != nil {
			target.transcript.messages = append(target.transcript.messages, message)
		}
	}
	return groups
}

func mergeImportedChat(stageID string, previous, changed, source []chatItem) []chatItem {
	ranks := make(map[string]float64, len(source))
	for index, item := range source {
		ranks[item["id"].(string)] = float64(index)
	}
	merged := make(map[string]chatItem, len(previous)+len(changed))
	ids := make([]string, 0, len(previous)+len(changed))
	lastRank := -1.0
	for _, item := range previous {
		id := item["id"].(string)
		if item["kind"] == "state" {
			continue
		}
		ids = append(ids, id)
		merged[id] = item
		if rank, found := ranks[id]; found {
			lastRank = rank
		} else {
			lastRank += 1.0 / float64(len(previous)+1)
			ranks[id] = lastRank
		}
	}
	for _, item := range changed {
		id := item["id"].(string)
		update := maps.Clone(item)
		update["stageId"], update["revision"] = stageID, int64(1)
		if old := merged[id]; old != nil {
			update["at"], update["revision"] = old["at"], importNumber(old["revision"])+1
		} else {
			ids = append(ids, id)
		}
		merged[id] = update
	}
	slices.SortStableFunc(ids, func(a, b string) int {
		if ranks[a] < ranks[b] {
			return -1
		}
		if ranks[a] > ranks[b] {
			return 1
		}
		return 0
	})
	result := make([]chatItem, 0, len(ids))
	for _, id := range ids {
		result = append(result, merged[id])
	}
	return result
}

func importNumber(value any) int64 {
	switch number := value.(type) {
	case int:
		return int64(number)
	case int64:
		return number
	case float64:
		return int64(number)
	}
	return 0
}
