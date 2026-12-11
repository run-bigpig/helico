package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"helico/internal/agents/claude"
	"helico/internal/agents/codex"
	"helico/internal/agents/jsonrpc"
	"helico/internal/daemon"
	"helico/internal/protocol"
	"helico/internal/store"
)

type chatSession struct {
	mu                     sync.Mutex
	conversationID         string
	sessionID              string
	account                string
	logPath                string
	chat                   *chatDriver
	offset                 int64
	unfinishedLine         string
	skippingLine           bool
	wireFreshStderr        bool
	stderr                 string
	lostClaudeID           string
	savedMessages          int
	usageStartedAt         int64
	helperOf               *string
	starting               bool
	usesModelProvider      bool
	providerRoute          json.RawMessage
	handoffStarting        bool
	optionsPending         bool
	optionChanging         bool
	stopping               bool
	interrupting           bool
	exited                 bool
	cursorDeadline         *time.Timer
	cursorDeadlineAt       int64
	cursorDeadlineWatch    *cursorTurnWatch
	source                 *daemon.Client
	replies                map[string]chan jsonrpc.Frame
	claudeReplies          map[string]chan claude.Response
	externalWriteApprovals map[[32]byte]*externalWriteDecision
	terminalApprovals      map[terminalCommand]*terminalDecision
	done                   chan struct{}
}

func (s *Server) conversationView(conversation store.Conversation) store.Conversation {
	conversation.Preparing = s.investigationPreparation(conversation)
	if conversation.ID != "" {
		conversation.Delegation, _ = s.db.ConversationDelegation(s.ctx, conversation.ID)
	}
	_, conversation.Route, _ = s.providerForConversation(s.ctx, conversation)
	if conversation.SessionID == nil {
		return conversation
	}
	if session, found := s.chatSessions.Load(*conversation.SessionID); found {
		stage := session.(*chatSession)
		stage.mu.Lock()
		if !stage.exited {
			conversation.Starting = stage.starting
			activity := stage.activity()
			conversation.Chat = &store.ConversationActivity{Turn: activity, Request: stage.oldestApproval(), BetweenTurns: stage.betweenTurns(activity)}
			if activity == "idle" && s.promptSuggestions.Load() {
				conversation.Chat.Suggestion = stage.suggestion()
			}
		}
		stage.mu.Unlock()
	}
	return conversation
}

func (stage *chatSession) suggestion() string {
	if stage.chat.claude != nil {
		return stage.chat.claude.suggested
	}
	return ""
}

func (stage *chatSession) oldestApproval() *store.ConversationRequest {
	if len(stage.chat.pending) == 0 {
		return nil
	}
	for _, id := range stage.chat.order {
		item := stage.chat.items[id]
		requestID, _ := item["requestId"].(string)
		if _, waiting := stage.chat.pending[requestID]; !waiting {
			continue
		}
		tool, _ := item["tool"].(string)
		title, _ := item["title"].(string)
		decisions, _ := item["decisions"].([]string)
		kind, _ := item["kind"].(string)
		if kind == "question" {
			if questions, ok := item["questions"].([]claudeQuestion); ok && len(questions) != 0 {
				title = questions[0].Text
			}
			if questions, ok := item["questions"].([]protocol.DSHQuestion); ok && len(questions) != 0 {
				title = questions[0].Question
			}
			decisions = []string{}
		}
		return &store.ConversationRequest{
			ID: requestID, Kind: kind, Tool: optionalText(tool), Title: title, Decisions: decisions, Open: len(stage.chat.pending),
		}
	}
	return nil
}

func (stage *chatSession) activity() string {
	switch {
	case len(stage.chat.pending) != 0:
		return "awaiting"
	case stage.chat.turnRef != "" || stage.optionChanging || stage.chat.backgroundCount() != 0:
		return "running"
	default:
		return "idle"
	}
}

func (stage *chatSession) betweenTurns(activity string) bool {
	return activity == "running" && stage.chat.turnRef == "" && !stage.optionChanging && stage.chat.backgroundCount() != 0
}

func (s *Server) broadcastConversation(ctx context.Context, id string) {
	s.wakeAwake()
	s.wakeAgentDelegation()
	if conversation, err := s.db.Conversation(ctx, id); err == nil && string(conversation.Channel) == "null" {
		conversation = s.conversationView(conversation)
		s.conversationChanged(conversation)
		if mobile := s.mobile.Load(); mobile != nil {
			mobile.conversationChanged(ctx, conversation)
		}
		if s.sourceUpdates != nil {
			s.sourceUpdates.ConversationChanged()
		}
		if s.automatic != nil && conversation.AutoInvestigationID != nil {
			s.automatic.Changed()
		}
		if conversation.TaskID != nil {
			turn := ""
			if conversation.Chat != nil {
				turn = conversation.Chat.Turn
			}
			changed, err := s.db.SetTaskChatActivity(ctx, *conversation.TaskID, turn, conversation.Starting)
			if err != nil && ctx.Err() == nil {
				log.Printf("update task chat activity: %v", err)
			}
			if changed {
				if task, err := s.db.Task(ctx, *conversation.TaskID); err == nil {
					s.taskChanged(task)
				}
			}
		}
	}
}

func (s *Server) broadcastChatItems(id string, items []chatItem, replaceStage ...string) {
	if len(items) == 0 && len(replaceStage) == 0 {
		return
	}
	update := chatItemsUpdate{ConversationID: id, Items: items}
	if len(replaceStage) != 0 {
		update.ReplaceStage = replaceStage[0]
	} else if len(items) > 1 {
		// A daemon event can contain many chunks. Publish each streamed item at most once per batch.
		positions := make(map[chatItemIdentity]int)
		update.Items = make([]chatItem, 0, len(items))
		for _, item := range items {
			if item["kind"] == "assistant" || item["kind"] == "reasoning" {
				key := chatIdentity(item)
				if index, found := positions[key]; found {
					update.Items[index] = item
					continue
				}
				positions[key] = len(update.Items)
			}
			update.Items = append(update.Items, item)
		}
	}
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()
	for c := range s.clients {
		if value, watching := c.watching.Load(id); watching {
			watch := value.(*chatWatch)
			watch.mu.Lock()
			switch {
			case watch.closed:
			case watch.ready:
				c.sendChatUpdate(watch, update)
			case len(watch.pending) >= cap(c.out):
				c.cancel()
			default:
				watch.pending = append(watch.pending, update)
			}
			watch.mu.Unlock()
		}
	}
}

func (s *Server) chatStage(agent, conversationID, sessionID, stageID, cwd string, references, modes []string,
	starting, locked bool, providerRoute json.RawMessage) (*chatSession, error) {
	chat := newChatDriver(agent, stageID)
	chat.cwd, chat.references, chat.locked = cwd, references, locked
	chat.offeredModes = modes
	chat.providerModels = modelProviderCatalog(agent, providerRoute)
	path := s.chatLog(conversationID, stageID)
	offset, err := readChatLog(path, chat)
	if err != nil {
		return nil, err
	}
	if err := trimTornChatRecord(path); err != nil {
		return nil, err
	}
	var stale []chatRecord
	for _, request := range chat.pendingIDs(false) {
		if chat.pending[request].ExternalWrite || chat.pending[request].Terminal {
			stale = append(stale, chatRecord{Dir: "answer", At: time.Now().UnixMilli(), RequestID: request, Resolution: "cancelled"})
		} else if chat.pending[request].Browser {
			s.browser.mu.Lock()
			_, live := s.browser.requests[request]
			s.browser.mu.Unlock()
			if !live {
				stale = append(stale, chatRecord{Dir: "answer", At: time.Now().UnixMilli(), RequestID: request, Resolution: "cancelled"})
			}
		}
	}
	if err := appendChatRecords(path, stale); err != nil {
		return nil, err
	}
	for _, record := range stale {
		chat.apply(record)
	}
	chat.lastActive = max(chat.lastActive, time.Now().UnixMilli())
	return &chatSession{
		conversationID: conversationID, sessionID: sessionID, logPath: path, chat: chat,
		offset: offset, starting: starting, wireFreshStderr: starting,
		usesModelProvider: len(providerRoute) > 0 && string(providerRoute) != "null", providerRoute: providerRoute, replies: map[string]chan jsonrpc.Frame{},
		claudeReplies: map[string]chan claude.Response{}, done: make(chan struct{}),
	}, nil
}

// Event offsets describe UTF-16 code units, as in the original daemon protocol.
func skipChatUnits(data string, units int64) string {
	for offset, char := range data {
		if units <= 0 {
			return data[offset:]
		}
		units--
		if char > 0xffff {
			units--
		}
	}
	return ""
}

func (s *Server) ingestChatOutput(stage *chatSession, data string, offset int64, flush bool) ([]chatRecord, error) {
	var inputs []wireInput
	var capture *[]wireInput
	if s.wire.enabled.Load() {
		capture = &inputs
	}
	records, err := stage.ingest(data, offset, flush, capture)
	if err == nil {
		s.recordWire(stage.conversationID, stage.chat.stageID, inputs...)
	}
	return records, err
}

func (stage *chatSession) ingest(data string, offset int64, flush bool, wire *[]wireInput) ([]chatRecord, error) {
	received := stage.offset + int64(textLength(stage.unfinishedLine))
	if offset < received {
		data = skipChatUnits(data, received-offset)
		offset = received
	}
	records := []chatRecord{}
	unfinished := stage.unfinishedLine
	gap, skipping := offset > received, stage.skippingLine
	if gap {
		unfinished = ""
		skipping = true
		now := time.Now().UnixMilli()
		item := chatItem{
			"id": "replay-gap", "kind": "notice", "stageId": stage.chat.stageID,
			"revision": 1, "at": now, "level": "warning", "text": "Daemon 回放缓冲区已丢失部分会话输出。",
		}
		records = append(records, chatRecord{Dir: "item", At: now, Item: item})
		if wire != nil {
			*wire = append(*wire, wireInput{"note", "core 不在线时有一部分输出没能保存下来"})
		}
	} else {
		offset = stage.offset
	}
	if skipping {
		// The retained buffer may begin inside a line, including when the newline is in a later event.
		if index := strings.IndexByte(data, '\n'); index >= 0 {
			offset += int64(textLength(data[:index+1]))
			data, skipping = data[index+1:], false
		} else {
			offset += int64(textLength(data))
			data = ""
		}
		gapEnd := offset
		records = append(records, chatRecord{Dir: "in", At: time.Now().UnixMilli(), Frame: json.RawMessage("null"), End: &gapEnd})
	}
	data = unfinished + data
	for {
		line, rest, complete := strings.Cut(data, "\n")
		if !complete && (!flush || line == "") {
			break
		}
		offset += int64(textLength(line))
		if complete {
			offset++
		}
		if wire != nil {
			*wire = append(*wire, wireInput{"stdout", line})
		}
		record := chatRecord{Dir: "in", At: time.Now().UnixMilli(), Frame: json.RawMessage("null")}
		end := offset
		record.End = &end
		if json.Valid([]byte(line)) {
			record.Frame = json.RawMessage(line)
			if stage.chat.claude != nil {
				record.Frame, record.claudeQuota = claude.LoggedFrame(record.Frame)
			} else if stage.chat.zcode != nil {
				record.Frame = zcodeLoggedFrame(record.Frame)
			} else if stage.chat.pi != nil {
				record.Frame = piLoggedFrame(record.Frame)
			} else if stage.chat.agent == "codex" {
				var frame jsonrpc.Frame
				if json.Unmarshal(record.Frame, &frame) == nil && frame.Method == "" && frame.Error == nil {
					switch stage.chat.requests[jsonrpc.ID(frame.ID)] {
					case "config/read":
						// The effective config can include credentials. Keep only the model and MCP server names.
						frame.Result = encodeJSON(codex.SummarizeConfig(frame.Result))
						record.Frame = encodeJSON(frame)
					case codexListTerminals:
						var list codexTerminalList
						if json.Unmarshal(frame.Result, &list) == nil {
							frame.Result = encodeJSON(list)
							record.Frame = encodeJSON(frame)
						}
					}
				}
			}
		}
		records = append(records, record)
		data = rest
	}
	if err := appendChatRecords(stage.logPath, records); err != nil {
		return nil, err
	}
	stage.offset, stage.unfinishedLine, stage.skippingLine = offset, strings.Clone(data), skipping
	return records, nil
}

// Call with stage.mu held so a daemon replay and a live event cannot update the same offset twice.
func (s *Server) applyChatRecords(ctx context.Context, stage *chatSession, records []chatRecord) error {
	var items []chatItem
	reconnecting := stage.chat.codexReconnecting
	for _, record := range records {
		previousTurn := stage.chat.turnRef
		var watch *cursorTurnWatch
		var before cursorTurnWatch
		if stage.chat.agent == "cursor" {
			watch = stage.chat.acp.cursorWatch
			if watch != nil {
				before = *watch
			}
		}
		items = append(items, stage.chat.apply(record)...)
		if stage.chat.agent == "cursor" {
			s.recordCursorLifecycle(stage, record, watch, before)
		}
		if stage.helperOf != nil && stage.chat.turnRef != "" && stage.chat.turnRef != previousTurn {
			if err := s.beginHelperTurn(ctx, stage, record.At); err != nil && ctx.Err() == nil {
				log.Printf("Record helper turn start: %v", err)
			}
		}
		if record.claudeQuota != nil {
			s.recordClaudeQuota(stage, record.claudeQuota, record.At)
		}
		if stage.chat.agent == "codex" && record.Dir == "in" {
			var frame jsonrpc.Frame
			if json.Unmarshal(record.Frame, &frame) == nil && frame.Method == "account/rateLimits/updated" {
				s.recordCodexQuota(stage, frame.Params, record.At)
			}
		}
	}
	s.armCursorDeadline(stage)
	if err := s.db.UpdateStageReplay(ctx, stage.chat.stageID, stage.chat.threadID, stage.offset); err != nil {
		return err
	}
	if err := s.persistChatMessages(ctx, stage); err != nil {
		return err
	}
	if stage.helperOf != nil {
		if err := s.observeHelperTurns(ctx, items); err != nil && ctx.Err() == nil {
			log.Printf("Record helper turn end: %v", err)
		}
		items = s.decorateHelperCosts(ctx, items)
	}
	s.observeDiscussionTurns(stage, items, reconnecting != stage.chat.codexReconnecting)
	if err := s.observeConversationTitle(ctx, stage.conversationID, items); err != nil && ctx.Err() == nil {
		log.Printf("Record conversation title round: %v", err)
	}
	if err := s.recordDashboardTurns(ctx, stage.chat.stageID, stage.conversationID, stage.chat.agent, stage.chat.model, items); err != nil && ctx.Err() == nil {
		log.Printf("Record conversation turn: %v", err)
	}
	observed, usageErr := s.observeLiveUsage(ctx, store.ConversationStage{ID: stage.chat.stageID, Agent: stage.chat.agent,
		StartedAt: stage.chat.firstRecordAt, Account: optionalText(stage.account), ProviderSessionID: optionalText(stage.chat.threadID)},
		items, &stage.usageStartedAt, stage.usesModelProvider)
	if observed {
		s.broadcast("usage.analyticsChanged", struct{}{})
	}
	if usageErr != nil && ctx.Err() == nil {
		log.Printf("Record conversation usage: %v", usageErr)
	}
	if stage.chat.claude != nil && len(stage.chat.optionChanges) != 0 {
		stage.optionsPending = true
		if err := s.persistChatOptions(ctx, stage); err != nil {
			return err
		}
		clear(stage.chat.optionChanges)
	}
	if stage.chat.agent == "dsh" && stage.optionsPending {
		if err := s.persistChatOptions(ctx, stage); err != nil {
			return err
		}
	}
	if slices.ContainsFunc(items, func(item chatItem) bool {
		return item["kind"] == "usageLimit" || item["kind"] == "turn" && item["state"] == "completed"
	}) {
		s.observeUsageLimits(ctx, stage, items)
	} else {
		s.broadcastChatItems(stage.conversationID, items)
	}
	for _, item := range items {
		if item["tool"] == agentTerminalTool && item["resolution"] == "cancelled" {
			if request, ok := item["requestId"].(string); ok {
				stage.cancelTerminalApproval(request)
			}
		}
		if item["tool"] == "browser_host" && item["resolution"] == "cancelled" {
			if request, ok := item["requestId"].(string); ok {
				s.cancelBrowserHost(request)
			}
		}
	}
	for _, record := range records {
		if record.Dir != "in" {
			continue
		}
		if stage.chat.claude != nil {
			var frame claude.Frame
			if json.Unmarshal(record.Frame, &frame) != nil {
				continue
			}
			if frame.Type == "result" && frame.Failed && frame.SessionID != "" &&
				slices.Contains(frame.Errors, "No conversation found with session ID: "+frame.SessionID) {
				stage.lostClaudeID = frame.SessionID
			}
			if frame.Type == "control_response" {
				if reply := stage.claudeReplies[frame.Response.ID]; reply != nil {
					select {
					case reply <- frame.Response:
					default:
					}
				}
			}
			continue
		}
		var frame jsonrpc.Frame
		if stage.chat.pi != nil {
			var response piFrame
			if json.Unmarshal(record.Frame, &response) != nil || response.Type != "response" || response.ID == "" {
				continue
			}
			frame.ID, frame.Result = encodeJSON(response.ID), response.Data
			if !response.Success {
				frame.Error = &jsonrpc.Error{Message: response.Error}
			}
		} else if json.Unmarshal(record.Frame, &frame) != nil {
			continue
		}
		if frame.Method == "" {
			if reply := stage.replies[jsonrpc.ID(frame.ID)]; reply != nil {
				select {
				case reply <- frame:
				default:
				}
			}
		}
	}
	return nil
}

func (s *Server) persistChatMessages(ctx context.Context, stage *chatSession) error {
	for _, message := range stage.chat.messages[stage.savedMessages:] {
		if err := s.db.RecordChatMessage(ctx, stage.chat.stageID, message.role, message.key, message.text, message.complete, message.at); err != nil {
			return err
		}
		stage.savedMessages++
	}
	return nil
}

func (s *Server) finishChatSession(ctx context.Context, stage *chatSession, code *int) error {
	if stage.exited {
		return nil
	}
	wireCode := code
	if stage.stopping {
		code = nil
	}
	if stage.unfinishedLine != "" {
		records, err := s.ingestChatOutput(stage, "", stage.offset+int64(textLength(stage.unfinishedLine)), true)
		if err != nil {
			return err
		}
		if err := s.applyChatRecords(ctx, stage, records); err != nil {
			return err
		}
	}
	if stage.optionsPending {
		if err := s.persistChatOptions(ctx, stage); err != nil {
			return err
		}
	}
	if stage.handoffStarting {
		if err := s.db.DiscardChatStage(ctx, stage.conversationID, stage.chat.stageID, stage.sessionID); err != nil {
			return err
		}
		_ = os.Remove(stage.logPath)
	} else {
		record := chatRecord{Dir: "exit", At: time.Now().UnixMilli(), Code: encodeJSON(code), Stderr: &stage.stderr}
		if err := appendChatRecords(stage.logPath, []chatRecord{record}); err != nil {
			return err
		}
		if err := s.applyChatRecords(ctx, stage, []chatRecord{record}); err != nil {
			return err
		}
		if err := s.db.FinishChatStage(ctx, stage.chat.stageID, stage.sessionID, code); err != nil {
			return err
		}
		resumeID := &stage.chat.threadID
		if stage.chat.pi != nil {
			resumeID = &stage.chat.pi.sessionFile
		}
		s.observeNativeSession(ctx, stage.conversationID, stage.chat.agent, resumeID, false)
	}
	if s.wire.enabled.Load() {
		s.recordWire(stage.conversationID, stage.chat.stageID, wireInput{"exit", string(encodeJSON(map[string]*int{"code": wireCode}))})
	}
	stage.exited = true
	if stage.chat.agent == "zcode" && stage.usesModelProvider {
		s.removeZCodeProvider(stage.conversationID, stage.chat.stageID)
	}
	s.armCursorDeadline(stage)
	close(stage.done)
	for id, reply := range stage.replies {
		close(reply)
		delete(stage.replies, id)
	}
	for id, reply := range stage.claudeReplies {
		close(reply)
		delete(stage.claudeReplies, id)
	}
	s.chatSessions.Delete(stage.sessionID)
	return nil
}

func (s *Server) agentEvent(conn *daemon.Client, event daemon.Event) bool {
	value, found := s.chatSessions.Load(event.SessionID)
	if !found {
		return false
	}
	stage := value.(*chatSession)
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	stage.mu.Lock()
	if stage.source != conn {
		stage.mu.Unlock()
		return true
	}
	var err error
	activity := stage.activity()
	between := stage.betweenTurns(activity)
	approval := stage.oldestApproval()
	suggestion := stage.suggestion()
	switch event.Event {
	case "data":
		if event.Offset != nil && !stage.exited {
			var records []chatRecord
			records, err = s.ingestChatOutput(stage, event.Data, *event.Offset, false)
			if err == nil && len(records) != 0 {
				err = s.applyChatRecords(ctx, stage, records)
				if err == nil {
					err = s.answerAgentRequests(ctx, conn, stage)
				}
				if err == nil && stage.interrupting {
					err = s.interruptChat(ctx, conn, stage)
				}
				if err == nil {
					err = s.pumpChatQueue(ctx, conn, stage)
				}
			}
		}
	case "stderr":
		stage.stderr += event.Data
		stage.stderr = stage.stderr[max(0, len(stage.stderr)-64*1024):]
		s.recordWire(stage.conversationID, stage.chat.stageID, wireInput{"stderr", event.Data})
	case "exit":
		err = s.finishChatSession(ctx, stage, event.ExitCode)
	}
	nextApproval := stage.oldestApproval()
	approvalChanged := (approval == nil) != (nextApproval == nil) ||
		approval != nil && nextApproval != nil && (approval.ID != nextApproval.ID || approval.Open != nextApproval.Open)
	nextActivity := stage.activity()
	changed := activity != nextActivity || between != stage.betweenTurns(nextActivity) || approvalChanged || suggestion != stage.suggestion()
	exited := stage.exited
	stage.mu.Unlock()
	if err != nil && ctx.Err() == nil {
		log.Printf("chat session %s: %v", stage.chat.stageID, err)
	}
	if changed || exited {
		s.broadcastConversation(ctx, stage.conversationID)
	}
	if exited {
		_ = conn.Call(ctx, "release", map[string]string{"sessionId": stage.sessionID}, nil)
	}
	return true
}

func (s *Server) attachChat(ctx context.Context, conn *daemon.Client, stage *chatSession) error {
	stage.mu.Lock()
	defer stage.mu.Unlock()
	if stage.exited || stage.source == conn {
		return nil
	}
	var view daemon.Snapshot
	err := conn.Call(ctx, "attach", map[string]string{"sessionId": stage.sessionID}, &view)
	if err != nil {
		if err.Error() == "session-not-found" {
			return s.finishChatSession(ctx, stage, nil)
		}
		return err
	}
	if stage.wireFreshStderr && view.Stderr != nil && *view.Stderr != "" {
		s.recordWire(stage.conversationID, stage.chat.stageID, wireInput{"stderr", *view.Stderr})
	}
	stage.wireFreshStderr = false
	records, err := s.ingestChatOutput(stage, view.Buffer, view.BufferStart, false)
	if err != nil {
		return err
	}
	if err := s.applyChatRecords(ctx, stage, records); err != nil {
		return err
	}
	stage.source = conn
	if !view.Exited {
		s.syncClaudePromptSuggestions(ctx, stage)
	}
	if view.Stderr != nil {
		stage.stderr = *view.Stderr
	}
	if view.Exited {
		if err := s.finishChatSession(ctx, stage, view.ExitCode); err != nil {
			return err
		}
		_ = conn.Call(ctx, "release", map[string]string{"sessionId": stage.sessionID}, nil)
	} else if err := s.answerAgentRequests(ctx, conn, stage); err != nil {
		stage.source = nil
		return err
	} else if err := s.pumpChatQueue(ctx, conn, stage); err != nil {
		stage.source = nil
		return err
	} else if stage.interrupting {
		return s.interruptChat(ctx, conn, stage)
	}
	s.armCursorDeadline(stage)
	return nil
}

func (s *Server) interruptChat(ctx context.Context, conn *daemon.Client, stage *chatSession) error {
	if stage.chat.pi != nil {
		if stage.chat.turnRef == "" {
			return protocol.Reject("chat-idle", "没有正在执行的回合")
		}
		frame := piCommand("pi-abort-"+uuid.NewString(), "abort", nil)
		return s.sendChatFrame(ctx, conn, stage, frame, nil, "", nil, nil)
	}
	if stage.chat.zcode != nil {
		if stage.chat.turnRef == "" {
			return protocol.Reject("chat-idle", "没有正在执行的回合")
		}
		for _, requestID := range append(stage.chat.pendingIDs(false), stage.chat.pendingIDs(true)...) {
			pending := stage.chat.pending[requestID]
			if pending.ZCode {
				reply := jsonrpc.Frame{ID: pending.ID, Result: zcodeRefusal("用户停止了本回合。")}
				if pending.ZCodeQuestion || pending.Plan {
					reply.Result = zcodeCancelInput()
				}
				if err := s.sendCodex(ctx, conn, stage, reply, ""); err != nil {
					return err
				}
			}
		}
		frame := zcodeCommandFrame("zcode-stop-"+uuid.NewString(), &stage.chat.zcode.session, "stop", map[string]any{})
		return s.sendCodex(ctx, conn, stage, frame, "")
	}
	if stage.chat.claude != nil {
		return s.interruptClaude(ctx, conn, stage)
	}
	if stage.chat.acp != nil {
		if stage.chat.turnRef == "" || stage.chat.acp.cancelled {
			stage.interrupting = false
			return nil
		}
		frame := acpRequest("", "session/cancel", map[string]string{"sessionId": stage.chat.threadID})
		err := s.sendCodex(ctx, conn, stage, frame, "")
		stage.interrupting = err != nil
		if err == nil {
			turn := stage.chat.turnRef
			time.AfterFunc(2*time.Second, func() {
				stage.mu.Lock()
				ongoing := !stage.exited && stage.chat.turnRef == turn
				if ongoing {
					stage.stopping = true
				}
				stage.mu.Unlock()
				if ongoing {
					s.killTaskChat(conn, stage.sessionID)
				}
			})
		}
		return err
	}
	return s.interruptCodex(ctx, conn, stage)
}

func (s *Server) interruptACPAndStop(ctx context.Context, conn *daemon.Client, stage *chatSession) error {
	stage.mu.Lock()
	if stage.starting {
		stage.mu.Unlock()
		return protocol.Reject("conversation-running", "conversation-running")
	}
	if !stage.exited && !stage.stopping {
		if stage.chat.turnRef == "" {
			stage.mu.Unlock()
			return protocol.Reject("chat-idle", "没有正在执行的回合")
		}
		if err := s.cancelACPForStop(ctx, conn, stage); err != nil {
			stage.mu.Unlock()
			return err
		}
	}
	stage.stopping = true
	s.armCursorDeadline(stage)
	stage.mu.Unlock()
	return s.awaitACPStop(stage)
}

// Call with stage.mu held, before setting stopping, so cancellation can be written to the daemon.
func (s *Server) cancelACPForStop(ctx context.Context, conn *daemon.Client, stage *chatSession) error {
	if stage.chat.turnRef == "" || stage.chat.acp.cancelled {
		return nil
	}
	if stage.chat.agent == "cursor" {
		for _, id := range append(stage.chat.pendingIDs(false), stage.chat.pendingIDs(true)...) {
			pending := stage.chat.pending[id]
			if pending.ACP == nil && pending.CursorMethod == "" {
				continue
			}
			if err := s.sendCodex(ctx, conn, stage, cursorOutcome(pending.ID, "cancelled", nil), ""); err != nil {
				return err
			}
		}
	}
	frame := acpRequest("", "session/cancel", map[string]string{"sessionId": stage.chat.threadID})
	return s.sendCodex(ctx, conn, stage, frame, "")
}

func (s *Server) awaitACPStop(stage *chatSession) error {
	// The next turn resumes the provider session in a fresh process.
	delay := 3 * time.Second
	if stage.chat.agent == "cursor" {
		delay = 2 * time.Second
		stage.mu.Lock()
		if stage.chat.acp.cursorCancelAt != 0 {
			delay = time.Until(time.UnixMilli(stage.chat.acp.cursorCancelAt).Add(delay))
		}
		stage.mu.Unlock()
	}
	grace := time.NewTimer(delay)
	defer grace.Stop()
	select {
	case <-stage.done:
		return nil
	case <-s.ctx.Done():
		return s.ctx.Err()
	case <-grace.C:
	}
	stopCtx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
	defer cancel()
	current, err := s.readyDaemon(stopCtx)
	if err != nil {
		return err
	}
	_, err = s.stopChat(stopCtx, current, stage)
	return err
}

// A click can reach core after turn/start was sent but before Codex has assigned a turn ID.
func (s *Server) interruptCodex(ctx context.Context, conn *daemon.Client, stage *chatSession) error {
	if stage.chat.turnRef == "" {
		stage.interrupting = false
		records := []chatRecord{}
		for _, id := range stage.chat.pendingIDs(true) {
			records = append(records, chatRecord{Dir: "answer", At: time.Now().UnixMilli(), RequestID: id, Resolution: "cancelled"})
		}
		if len(records) == 0 {
			return nil
		}
		if err := appendChatRecords(stage.logPath, records); err != nil {
			return err
		}
		return s.applyChatRecords(ctx, stage, records)
	}
	if stage.chat.turnID == "" {
		stage.interrupting = true
		return nil
	}
	frame := jsonrpc.Request("helico-interrupt-"+uuid.NewString(), "turn/interrupt", map[string]string{
		"threadId": stage.chat.threadID, "turnId": stage.chat.turnID,
	})
	err := s.sendCodex(ctx, conn, stage, frame, "")
	stage.interrupting = err != nil
	return err
}

func (s *Server) recoverChats(ctx context.Context, conn *daemon.Client) error {
	s.chatRecoveryMu.Lock()
	defer s.chatRecoveryMu.Unlock()
	if s.chatRecoveryConn == conn {
		return nil
	}
	stages, err := s.db.ActiveStages(ctx)
	if err != nil {
		return err
	}
	for _, persisted := range stages {
		if !supportedChatAgent(persisted.Agent) {
			continue
		}
		active, found := s.chatSessions.Load(*persisted.SessionID)
		if !found {
			conversation, err := s.db.Conversation(ctx, persisted.ConversationID)
			if err != nil {
				return err
			}
			if conversation.Agent != persisted.Agent && conversation.SessionID != nil && *conversation.SessionID == *persisted.SessionID {
				if _, launching := s.chatLaunching.Load(conversation.ID); launching {
					continue
				}
				if err := s.discardUncommittedHandoff(ctx, conn, persisted); err != nil {
					return err
				}
				continue
			}
			var references []string
			_ = json.Unmarshal(conversation.ReferencePaths, &references)
			locked := string(conversation.Channel) != "null"
			modes := chatPermissionModes(persisted.Agent, persisted.PlanOnly, locked || conversation.WorkspaceReadOnly, conversation.AllowBypass)
			stage, err := s.chatStage(persisted.Agent, persisted.ConversationID, *persisted.SessionID, persisted.ID,
				conversation.WorkspacePath, references, modes, false, locked, persisted.ProviderRoute)
			if err != nil {
				return err
			}
			stage.account = derefText(persisted.Account)
			stage.helperOf = conversation.HelperOf
			if err := s.persistChatMessages(ctx, stage); err != nil {
				return err
			}
			if len(stage.chat.optionChanges) != 0 {
				if err := s.persistChatOptions(ctx, stage); err != nil {
					return err
				}
				if stage.chat.claude != nil {
					clear(stage.chat.optionChanges)
				}
			}
			active, _ = s.chatSessions.LoadOrStore(stage.sessionID, stage)
		}
		stage := active.(*chatSession)
		if err := s.attachChat(ctx, conn, stage); err != nil {
			return err
		}
		stage.mu.Lock()
		missingCatalog := stage.chat.agent == "codex" && !stage.starting && !stage.exited && len(stage.chat.modelList) == 0
		missingClaudeHandshake := stage.chat.claude != nil && !stage.starting && !stage.exited && !stage.chat.ready()
		stage.mu.Unlock()
		if !found && missingCatalog {
			s.loadStageCodexCatalog(ctx, conn, stage, true)
		}
		if !found && missingClaudeHandshake {
			probe, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := s.initializeClaudeProtocol(probe, conn, stage)
			cancel()
			if err != nil && ctx.Err() == nil {
				log.Printf("recover Claude Code handshake for stage %s: %v", stage.chat.stageID, err)
			}
		}
		stage.mu.Lock()
		if stage.chat.handoff != nil && stage.chat.ready() && !stage.starting && !stage.exited {
			conversation, err := s.db.Conversation(ctx, stage.conversationID)
			if err == nil {
				err = s.sendPendingHandoff(ctx, conn, stage, conversation)
			}
			if err != nil && ctx.Err() == nil {
				log.Printf("recover handoff for stage %s: %v", stage.chat.stageID, err)
			}
		}
		stage.mu.Unlock()
	}
	s.chatRecoveryConn = conn
	return nil
}

func (s *Server) discardUncommittedHandoff(ctx context.Context, conn *daemon.Client, stage store.ConversationStage) error {
	// The old agent stays selected until commit. This process never received the handoff note.
	stop, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	id := *stage.SessionID
	if err := conn.Call(stop, "kill", map[string]any{"sessionId": id, "force": true}, nil); err != nil && err.Error() != "session-not-found" {
		return err
	}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := conn.Call(stop, "release", map[string]string{"sessionId": id}, nil)
		if err == nil || err.Error() == "session-not-found" {
			break
		}
		if err.Error() != "session-running" {
			return err
		}
		select {
		case <-stop.Done():
			return stop.Err()
		case <-ticker.C:
		}
	}
	if err := s.db.DiscardChatStage(ctx, stage.ConversationID, stage.ID, id); err != nil {
		return err
	}
	_ = os.Remove(s.chatLog(stage.ConversationID, stage.ID))
	if stage.Agent == "zcode" && len(stage.ProviderRoute) > 0 && string(stage.ProviderRoute) != "null" {
		s.removeZCodeProvider(stage.ConversationID, stage.ID)
	}
	return nil
}

func (s *Server) answerAgentRequests(ctx context.Context, conn *daemon.Client, stage *chatSession) error {
	if stage.chat.claude != nil {
		return s.answerClaudeRequests(ctx, conn, stage)
	}
	return s.answerCodexRequests(ctx, conn, stage)
}

func (s *Server) loadStageCodexCatalog(ctx context.Context, conn *daemon.Client, stage *chatSession, readConfig bool) {
	if stage.chat.locked || stage.chat.providerModels != nil {
		return
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := s.callCodex(probe, conn, stage, jsonrpc.Request("helico-models", "model/list", map[string]any{})); err == nil && readConfig {
		_, _ = s.callCodex(probe, conn, stage, jsonrpc.Request("helico-config", "config/read", map[string]string{"cwd": stage.chat.cwd}))
	}
}

func (s *Server) answerCodexRequests(ctx context.Context, conn *daemon.Client, stage *chatSession) error {
	requests := make([]string, 0, len(stage.chat.automatic))
	for id := range stage.chat.automatic {
		requests = append(requests, id)
	}
	sort.Strings(requests)
	for _, id := range requests {
		if err := s.sendCodex(ctx, conn, stage, stage.chat.automatic[id], ""); err != nil {
			return err
		}
	}
	chat := stage.chat
	if chat.agent == "codex" && chat.threadID != "" && chat.codexBackground.listing == "" && len(chat.unlistedCodexBackground()) != 0 {
		return s.sendCodex(ctx, conn, stage, jsonrpc.Request("helico-terminals-"+uuid.NewString(), codexListTerminals,
			map[string]string{"threadId": chat.threadID}), "")
	}
	return nil
}

func (s *Server) sendCodex(ctx context.Context, conn *daemon.Client, stage *chatSession, frame jsonrpc.Frame, ref string, images ...chatImage) error {
	return s.sendChatFrame(ctx, conn, stage, encodeJSON(frame), nil, ref, images, nil)
}

func (s *Server) sendChatFrame(ctx context.Context, conn *daemon.Client, stage *chatSession, logged, wire json.RawMessage, ref string, images []chatImage, references []json.RawMessage) error {
	// Callers hold stage.mu, which keeps incoming replies behind the durable outgoing frame.
	if stage.exited || stage.stopping {
		return protocol.Reject("chat-not-running", "chat-not-running")
	}
	if stage.source != conn {
		return errors.New("chat session is awaiting daemon replay")
	}
	record := chatRecord{Dir: "out", At: time.Now().UnixMilli(), Frame: logged, Ref: ref, Images: images, References: references}
	if err := appendChatRecords(stage.logPath, []chatRecord{record}); err != nil {
		return err
	}
	if wire == nil {
		wire = logged
	}
	s.recordWire(stage.conversationID, stage.chat.stageID, wireInput{"stdin", string(wire)})
	params := map[string]string{"sessionId": stage.sessionID, "data": string(wire) + "\n"}
	if err := conn.Call(ctx, "write", params, nil); err != nil {
		return err
	}
	if strings.HasPrefix(ref, "source-comments:") || strings.HasPrefix(ref, "investigation:") || strings.HasPrefix(ref, "auto-investigate:") || strings.HasPrefix(ref, "agent-result:") {
		if err := appendChatRecords(stage.logPath, []chatRecord{{Dir: "receipt", At: time.Now().UnixMilli(), Ref: ref}}); err != nil {
			return err
		}
	}
	return s.applyChatRecords(ctx, stage, []chatRecord{record})
}

func (s *Server) callCodex(ctx context.Context, conn *daemon.Client, stage *chatSession, frame jsonrpc.Frame) (jsonrpc.Frame, error) {
	agent := "Codex"
	if stage.chat.zcode != nil {
		agent = "ZCode"
	} else if stage.chat.acp != nil {
		agent = "OpenCode"
		if stage.chat.agent == "dsh" {
			agent = "DeepSeek Harness"
		} else if stage.chat.agent == "cursor" {
			agent = "Cursor"
		}
	}
	return s.callChatRPC(ctx, conn, stage, agent, frame.Method, jsonrpc.ID(frame.ID), encodeJSON(frame))
}

func (s *Server) callChatRPC(ctx context.Context, conn *daemon.Client, stage *chatSession, agent, method, id string, frame json.RawMessage) (jsonrpc.Frame, error) {
	reply := make(chan jsonrpc.Frame, 1)
	stage.mu.Lock()
	stage.replies[id] = reply
	err := s.sendChatFrame(ctx, conn, stage, frame, nil, "", nil, nil)
	stage.mu.Unlock()
	defer func() {
		stage.mu.Lock()
		delete(stage.replies, id)
		stage.mu.Unlock()
	}()
	if err != nil {
		return jsonrpc.Frame{}, err
	}
	select {
	case result, open := <-reply:
		if !open {
			return result, errors.New(agent + " exited while " + method + " was pending")
		}
		if result.Error != nil {
			if stage.chat.acp != nil {
				var details struct{ Message string }
				if json.Unmarshal(result.Error.Data, &details) == nil && strings.TrimSpace(details.Message) != "" {
					return result, fmt.Errorf("%s %s: %s", agent, method, protocol.ClipText(details.Message, 2000))
				}
			}
			return result, fmt.Errorf("%s %s: %s", agent, method, protocol.ClipText(result.Error.Message, 2000))
		}
		return result, nil
	case <-ctx.Done():
		return jsonrpc.Frame{}, ctx.Err()
	case <-conn.Done():
		return jsonrpc.Frame{}, errors.New("daemon disconnected")
	}
}
