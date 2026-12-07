package core

import (
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"helico/internal/agents/jsonrpc"
	"helico/internal/daemon"
	"helico/internal/protocol"
	"helico/internal/store"
)

type chatWatch struct {
	mu      sync.Mutex
	ready   bool
	closed  bool
	pending []chatItemsUpdate
	streams map[chatItemIdentity]chatItem
}

type chatItemsUpdate struct {
	ConversationID string     `json:"conversationId"`
	Items          []chatItem `json:"items"`
	ReplaceStage   string     `json:"replaceStage,omitempty"`
}

type chatItemIdentity struct{ stage, id string }

func chatIdentity(item chatItem) chatItemIdentity {
	stage, _ := item["stageId"].(string)
	id, _ := item["id"].(string)
	return chatItemIdentity{stage, id}
}

func chatRevision(item chatItem) int {
	switch revision := item["revision"].(type) {
	case int:
		return revision
	case float64:
		return int(revision)
	default:
		return 0
	}
}

func isChatStream(item chatItem) bool {
	return item["streaming"] == true && (item["kind"] == "assistant" || item["kind"] == "reasoning")
}

func chatAppend(previous, item chatItem) string {
	if !isChatStream(previous) || !isChatStream(item) || len(previous) != len(item) {
		return ""
	}
	before, beforeOK := previous["text"].(string)
	after, afterOK := item["text"].(string)
	if !beforeOK || !afterOK || len(after) <= len(before) || !strings.HasPrefix(after, before) {
		return ""
	}
	for key, value := range previous {
		if key == "text" || key == "revision" {
			continue
		}
		current, exists := item[key]
		if !exists || !reflect.DeepEqual(value, current) {
			return ""
		}
	}
	return after[len(before):]
}

func (watch *chatWatch) close() {
	watch.mu.Lock()
	defer watch.mu.Unlock()
	watch.closed, watch.pending, watch.streams = true, nil, nil
}

func (c *client) finishWatch(watch *chatWatch, page conversationChatPage) {
	watch.mu.Lock()
	defer watch.mu.Unlock()
	if watch.closed {
		return
	}
	watch.streams = make(map[chatItemIdentity]chatItem)
	revisions := make(map[chatItemIdentity]int, len(page.Items))
	for _, item := range page.Items {
		key := chatIdentity(item)
		revisions[key] = chatRevision(item)
		if isChatStream(item) {
			watch.streams[key] = item
		}
	}
	// The snapshot can already contain updates queued while watchChat was loading.
	for _, update := range watch.pending {
		if update.ReplaceStage == "" {
			items := make([]chatItem, 0, len(update.Items))
			for _, item := range update.Items {
				key := chatIdentity(item)
				revision := chatRevision(item)
				if revision >= revisions[key] {
					items = append(items, item)
					revisions[key] = revision
				}
			}
			update.Items = items
		} else {
			maps.DeleteFunc(revisions, func(key chatItemIdentity, _ int) bool { return key.stage == update.ReplaceStage })
		}
		c.sendChatUpdate(watch, update)
	}
	watch.ready, watch.pending = true, nil
}

// Call with watch.mu held. Only append to items this watcher has already received.
func (c *client) sendChatUpdate(watch *chatWatch, update chatItemsUpdate) {
	if update.ReplaceStage != "" {
		maps.DeleteFunc(watch.streams, func(key chatItemIdentity, _ chatItem) bool { return key.stage == update.ReplaceStage })
	}
	items := make([]chatItem, 0, len(update.Items))
	var deltas []map[string]string
	for _, item := range update.Items {
		key := chatIdentity(item)
		previous := watch.streams[key]
		if isChatStream(item) {
			watch.streams[key] = item
		} else {
			delete(watch.streams, key)
		}
		if !watch.ready || update.ReplaceStage != "" {
			items = append(items, item)
			continue
		}
		if appendText := chatAppend(previous, item); appendText != "" {
			deltas = append(deltas, map[string]string{"conversationId": update.ConversationID, "stageId": key.stage, "itemId": key.id, "append": appendText})
		} else {
			items = append(items, item)
		}
	}
	if len(items) != 0 || update.ReplaceStage != "" {
		update.Items = items
		c.send(protocol.Notification{JSONRPC: "2.0", Method: "conversations.chatItems", Params: update})
	}
	for _, params := range deltas {
		c.send(protocol.Notification{JSONRPC: "2.0", Method: "conversations.chatDelta", Params: params})
	}
}

func (s *Server) readyDaemon(ctx context.Context) (*daemon.Client, error) {
	conn, err := s.sessionDaemon(ctx)
	if err != nil {
		return nil, err
	}
	return conn, s.recoverChats(ctx, conn)
}

func (s *Server) listConversations(ctx context.Context, filter store.ConversationFilter) ([]store.Conversation, error) {
	conversations, err := s.db.Conversations(ctx, filter)
	if err != nil {
		return nil, err
	}
	for _, conversation := range conversations {
		if conversation.SessionID != nil && supportedChatAgent(conversation.Agent) {
			if _, err := s.readyDaemon(ctx); err == nil {
				conversations, err = s.db.Conversations(ctx, filter)
				if err != nil {
					return nil, err
				}
			}
			break
		}
	}
	for index, conversation := range conversations {
		conversations[index] = s.conversationView(conversation)
	}
	return conversations, nil
}

type conversationInput struct {
	ID           string
	Before       string
	Limit        *int
	Text         string
	Images       []string
	References   []json.RawMessage
	Queue        bool
	Now          bool
	Steer        bool
	Ref          string
	RequestID    string
	Decision     string
	Choice       string
	Mode         string
	Option       string
	Value        string
	Message      string
	Answers      map[string][]string
	ItemID       string
	StageID      string
	Title        *string
	Pinned       *bool
	Archived     *bool
	scheduledRef string
}

func parseConversationQuery(raw json.RawMessage, paged bool) (conversationInput, error) {
	var input conversationInput
	var issues taskParamIssues
	fields := issues.params(raw)
	if fields == nil {
		return input, issues.err()
	}
	input.ID = issues.format(fields["id"], []any{"id"}, taskParamUUID, "uuid")
	if paged {
		input.Before = issues.format(fields["before"], []any{"before"}, taskParamUUID, "uuid")
		if limit, exists := fields["limit"]; exists {
			value := int(issues.integer(limit, []any{"limit"}, 1, 1000))
			input.Limit = &value
		}
	}
	return input, issues.err()
}

func (s *Server) conversationCall(ctx context.Context, client *client, method string, raw json.RawMessage) (any, error) {
	var input conversationInput
	switch method {
	case "conversations.get", "conversations.configuration", "conversations.stages", "conversations.chatItems":
		var err error
		input, err = parseConversationQuery(raw, method == "conversations.chatItems")
		if err != nil {
			return nil, err
		}
	case "conversations.rename", "conversations.setPinned", "conversations.setArchived":
		var issues taskParamIssues
		fields := issues.params(raw)
		if fields == nil {
			return nil, issues.err()
		}
		input.ID = issues.format(fields["id"], []any{"id"}, taskParamUUID, "uuid")
		switch method {
		case "conversations.rename":
			input.Title = issues.text(fields["title"], []any{"title"}, 1, 200, true)
		case "conversations.setPinned":
			input.Pinned = issues.boolean(fields["pinned"], []any{"pinned"})
		case "conversations.setArchived":
			input.Archived = issues.boolean(fields["archived"], []any{"archived"})
		}
		if err := issues.err(); err != nil {
			return nil, err
		}
	default:
		if json.Unmarshal(raw, &input) != nil || uuid.Validate(input.ID) != nil || len(input.ID) != 36 {
			return nil, invalid("id must be a UUID")
		}
	}
	switch method {
	case "conversations.send", "conversations.retryTurn", "conversations.sendQueued", "conversations.setOption", "conversations.delete", "conversations.handoff", "conversations.fork":
		s.agentDelegation.mu.Lock()
		defer s.agentDelegation.mu.Unlock()
	}
	switch method {
	case "conversations.send", "conversations.retryTurn", "conversations.stop", "conversations.respond", "conversations.interrupt", "conversations.sendQueued":
		at := time.Now().UnixMilli()
		s.beginLimitUserAction(input.ID)
		defer s.endLimitUserAction(input.ID)
		result, err := s.conversationCallWithInput(ctx, client, method, raw, input)
		if err == nil {
			s.releaseScheduledConversation(ctx, input.ID, at)
		}
		return result, err
	default:
		return s.conversationCallWithInput(ctx, client, method, raw, input)
	}
}

func (s *Server) conversationCallWithInput(ctx context.Context, client *client, method string, raw json.RawMessage, input conversationInput) (any, error) {
	if method == "conversations.unwatchChat" {
		if client != nil {
			if current, loaded := client.watching.LoadAndDelete(input.ID); loaded {
				current.(*chatWatch).close()
			}
		}
		return terminalOK, nil
	}
	conversation, err := s.db.Conversation(ctx, input.ID)
	if err != nil {
		return nil, err
	}
	if err := s.guardAgentCallConversation(ctx, conversation, method); err != nil {
		return nil, err
	}
	if err := s.guardSquadMember(ctx, conversation, method); err != nil {
		return nil, err
	}
	if string(conversation.Channel) != "null" {
		if client != nil && client.gateway {
			return nil, protocol.Reject("conversation-not-found", "no conversation "+input.ID)
		}
		switch method {
		case "conversations.send", "conversations.retryTurn", "conversations.respond", "conversations.interrupt", "conversations.stopBackground", "conversations.rename", "conversations.setPinned", "conversations.setArchived", "conversations.setOption", "conversations.sendQueued", "conversations.cancelQueued", "conversations.fork":
			return nil, protocol.Reject("channel-managed", "this conversation answers a chat platform; change it from its agent")
		}
	}
	if method == "conversations.helper" {
		helper, err := s.db.ConversationHelper(ctx, conversation.ID)
		if err != nil || helper == nil {
			return nil, err
		}
		if helper.SessionID != nil {
			if _, err := s.readyDaemon(ctx); err == nil {
				helper, err = s.db.ConversationHelper(ctx, conversation.ID)
				if err != nil || helper == nil {
					return nil, err
				}
			}
		}
		return s.conversationView(*helper), nil
	}
	if method == "conversations.handoff" {
		return s.handoffConversation(s.ctx, input.ID, raw)
	}
	if method == "conversations.fork" {
		return s.forkConversation(s.ctx, conversation, input)
	}
	if method == "conversations.setArchived" {
		return s.setConversationArchived(s.ctx, conversation.ID, *input.Archived)
	}
	if conversation.ArchivedAt != nil {
		switch method {
		case "conversations.send", "conversations.retryTurn", "conversations.respond", "conversations.interrupt", "conversations.stopBackground", "conversations.sendQueued", "conversations.cancelQueued":
			return nil, protocol.Reject("conversation-archived", "take the conversation out of the archive first")
		}
	}
	if (method == "conversations.send" || method == "conversations.retryTurn") && s.investigationPreparation(conversation) != nil {
		return nil, protocol.Reject("conversation-preparing", "the issue is still being fetched")
	}
	if method == "conversations.retryTurn" {
		return terminalOK, s.retryCursorTurn(s.ctx, conversation, input)
	}
	var conn *daemon.Client
	if conversation.SessionID != nil && supportedChatAgent(conversation.Agent) && method != "conversations.delete" {
		var connectionErr error
		conn, connectionErr = s.readyDaemon(ctx)
		if connectionErr == nil {
			conversation, err = s.db.Conversation(ctx, input.ID)
			if err != nil {
				return nil, err
			}
		} else {
			switch method {
			case "conversations.send", "conversations.interrupt", "conversations.stopBackground", "conversations.respond", "conversations.stop", "conversations.setOption", "conversations.sendQueued", "conversations.cancelQueued":
				return nil, connectionErr
			}
		}
	}
	switch method {
	case "conversations.get":
		return s.conversationView(conversation), nil
	case "conversations.configuration":
		return s.conversationConfiguration(ctx, conversation)
	case "conversations.delete":
		if string(conversation.Channel) == "null" {
			return terminalOK, s.deleteFreeConversation(s.ctx, conversation)
		}
		return terminalOK, s.deleteChannelConversation(ctx, conversation.ID)
	case "conversations.rename", "conversations.setPinned":
		return s.changeConversationLabel(ctx, method, input, conversation)
	case "conversations.setOption":
		return terminalOK, s.setConversationOption(ctx, conn, conversation, input.Option, strings.TrimSpace(input.Value))
	case "conversations.stages":
		return s.db.Stages(ctx, input.ID)
	case "conversations.chatItems":
		return s.conversationChatPage(ctx, input)
	case "conversations.watchChat":
		if input.Limit != nil && (*input.Limit <= 0 || *input.Limit > 1000) {
			return nil, invalid("limit must be between 1 and 1000")
		}
		watch := &chatWatch{}
		if previous, loaded := client.watching.Swap(input.ID, watch); loaded {
			previous.(*chatWatch).close()
		}
		page, err := s.conversationChatPage(ctx, input)
		if err != nil {
			client.watching.CompareAndDelete(input.ID, watch)
			watch.close()
			return nil, err
		}
		return watchedChatPage{page: page, watch: watch}, nil
	}
	if conversation.SessionID == nil {
		if method == "conversations.stop" {
			return conversation, nil
		}
		return nil, protocol.Reject("chat-not-running", "chat-not-running")
	}
	value, active := s.chatSessions.Load(*conversation.SessionID)
	if !active || conn == nil {
		return nil, protocol.Reject("chat-not-running", "chat-not-running")
	}
	stage := value.(*chatSession)
	if method == "conversations.send" {
		untrimmed := input.Text
		input.Text = strings.TrimSpace(input.Text)
		if input.Text == "" && len(input.Images) == 0 || len(input.Images) > 10 || textLength(input.Text) > 100000 ||
			input.Ref != "" && (uuid.Validate(input.Ref) != nil || len(input.Ref) != 36) {
			return nil, invalid("a message needs text or an image, and ref must be a UUID when supplied")
		}
		references, err := normalizeChatReferences(untrimmed, input.References)
		if err != nil {
			return nil, err
		}
		input.References = encodeChatReferences(references, 0)
		updated, stopped, err := s.refreshLiveDefaultModel(ctx, conn, conversation, stage)
		if err != nil {
			return nil, err
		}
		if stopped {
			if err := s.resumeScheduledConversation(ctx, updated, nil); err != nil {
				return nil, err
			}
			conversation, err = s.db.Conversation(ctx, input.ID)
			if err != nil {
				return nil, err
			}
			if conversation.SessionID == nil {
				return nil, protocol.Reject("chat-not-running", "chat-not-running")
			}
			value, found := s.chatSessions.Load(*conversation.SessionID)
			if !found {
				return nil, protocol.Reject("chat-not-running", "chat-not-running")
			}
			stage = value.(*chatSession)
		}
	}
	if method == "conversations.stop" {
		stopped, err := s.stopChat(ctx, conn, stage)
		if err == nil && conversation.AutoInvestigationID != nil {
			err = s.automatic.TakeOver(ctx, input.ID)
		}
		return stopped, err
	}
	if method == "conversations.interrupt" && stage.chat.acp != nil && stage.chat.agent != "opencode" {
		if err := s.interruptACPAndStop(ctx, conn, stage); err != nil {
			return nil, err
		}
		return terminalOK, nil
	}
	stage.mu.Lock()
	switch method {
	case "conversations.send":
		err = s.sendChatMessage(ctx, conn, stage, conversation, input)
	case "conversations.cancelQueued":
		if stage.exited || stage.stopping {
			err = protocol.Reject("chat-not-running", "chat-not-running")
		} else {
			err = s.recordChatQueue(ctx, stage, chatRecord{Ref: input.Ref})
		}
	case "conversations.sendQueued":
		err = s.sendQueuedChat(ctx, conn, stage, conversation, input)
	case "conversations.interrupt":
		err = s.interruptChat(ctx, conn, stage)
	case "conversations.stopBackground":
		err = s.stopBackground(ctx, conn, stage, input.ItemID)
	case "conversations.respond":
		approval, exists := stage.chat.pending[input.RequestID]
		switch {
		case input.RequestID == "" || textLength(input.RequestID) > 200:
			err = invalid("requestId must contain 1–200 characters")
		case !exists || input.scheduledRef != "" && !approval.Plan:
			err = protocol.Reject("chat-request-gone", "this request is no longer waiting for an answer")
		case approval.Browser:
			err = s.answerBrowserHost(ctx, stage, input)
		case approval.ExternalWrite:
			err = s.answerExternalWrite(ctx, stage, input)
		case approval.Terminal:
			err = s.answerTerminalApproval(ctx, stage, input)
		case approval.DSHLegacy:
			err = protocol.Reject("chat-request-gone", "this request belongs to an earlier DSH runtime")
		case approval.DSHQuestion:
			err = s.answerDSHQuestion(ctx, stage, input)
		case approval.DSHPlan:
			err = s.answerDSHPlan(ctx, stage, conversation, input)
		case approval.DSHOnce:
			err = s.answerDSHOnce(ctx, stage, input)
		case approval.CursorMethod != "":
			err = s.answerCursorRequest(ctx, conn, stage, conversation, input, approval)
		case approval.ZCodeQuestion:
			err = s.answerZCodeQuestion(ctx, conn, stage, input, approval)
		case approval.ZCode && approval.Plan:
			err = s.answerZCodePlan(ctx, conn, stage, conversation, input, approval)
		case approval.ZCode:
			err = s.answerZCodePermission(ctx, conn, stage, input, approval)
		case approval.ACPQuestion:
			option := ""
			if input.Decision == "allow" && len(input.Answers["question"]) == 1 {
				for _, offered := range approval.ACP.Options {
					if offered.Kind == "allow_once" && offered.OptionID == input.Answers["question"][0] {
						option = offered.OptionID
						break
					}
				}
			}
			if input.Decision != "deny" && option == "" {
				err = protocol.Reject("chat-option-invalid", "请选择提供的一个回答")
				break
			}
			err = s.sendCodex(ctx, conn, stage, jsonrpc.Frame{JSONRPC: "2.0", ID: approval.ID, Result: acpPermissionOutcome(option)}, "")
		case approval.ACP != nil:
			decision := input.Decision
			var planModeFrame jsonrpc.Frame
			var changePlanMode bool
			if approval.Plan && decision != "deny" {
				if conversation.PlanOnly || conversation.WorkspaceReadOnly {
					err = protocol.Reject("plan-only", "此阶段只能规划，请先保存计划")
					break
				}
				if input.Mode != "" && input.Mode != "ask" {
					err = protocol.Reject("chat-option-invalid", "此计划只能在默认模式执行")
					break
				}
				if decision == "allowForSession" && input.Choice == "" {
					decision = "allow"
				}
				if stage.chat.agent == "codebuddy" {
					planModeFrame, changePlanMode, err = stage.chat.acpOption("permissionMode", "ask")
					if err != nil {
						break
					}
				}
			}
			option := approval.ACP.option(decision, input.Choice)
			note := ""
			denialNote := stage.chat.agent == "codearts" || stage.chat.agent == "gemini" || stage.chat.agent == "kimi" || stage.chat.agent == "codebuddy" || stage.chat.agent == "antigravity" || stage.chat.agent == "cursor"
			if denialNote && input.Decision == "deny" {
				note = strings.TrimSpace(input.Message)
			}
			if option == "" && (input.Decision != "deny" || input.Choice != "") {
				err = protocol.Reject("chat-option-invalid", "this request does not offer that decision")
			} else if textLength(note) > 2000 {
				err = invalid("message may contain at most 2000 characters")
			} else {
				if denialNote && input.Decision == "deny" && input.Choice == "" {
					option = ""
				}
				err = s.sendCodex(ctx, conn, stage, jsonrpc.Frame{JSONRPC: "2.0", ID: approval.ID, Result: acpPermissionOutcome(option)}, "")
				if err == nil && changePlanMode {
					err = s.sendCodex(ctx, conn, stage, planModeFrame, "")
				}
				if err == nil && note != "" {
					err = s.sendChatMessage(ctx, conn, stage, conversation, conversationInput{Text: note, Queue: true})
				}
				if err == nil && approval.Plan && decision != "deny" {
					err = s.db.SetConversationPermissionMode(ctx, conversation.ID, "ask")
					markdown, _ := stage.chat.items["a:"+input.RequestID]["detail"].(string)
					if err == nil && conversation.TaskID != nil && markdown != "" {
						_, err = s.keepTaskPlan(ctx, *conversation.TaskID, stage.chat.stageID, input.RequestID, conversation.Agent, markdown, true)
					}
				}
			}
		case approval.Claude != nil:
			err = s.respondToClaude(ctx, conn, stage, conversation, input, approval)
		case approval.Plan:
			err = s.respondToCodexPlan(ctx, conn, stage, conversation, input)
		case approval.Decisions[input.Decision] == nil || input.Choice != "":
			err = protocol.Reject("chat-option-invalid", "this request does not offer that decision")
		default:
			frame := jsonrpc.Frame{ID: approval.ID, Result: encodeJSON(map[string]json.RawMessage{
				"decision": approval.Decisions[input.Decision],
			})}
			err = s.sendCodex(ctx, conn, stage, frame, "")
		}
	}
	stage.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if conversation.AutoInvestigationID != nil && (method == "conversations.send" || method == "conversations.respond") {
		if err := s.automatic.TakeOver(ctx, input.ID); err != nil {
			return nil, err
		}
	}
	s.broadcastConversation(ctx, input.ID)
	return terminalOK, nil
}

func (s *Server) changeConversationLabel(ctx context.Context, method string, input conversationInput, conversation store.Conversation) (store.Conversation, error) {
	var err error
	switch method {
	case "conversations.rename":
		if conversation.HelperOf != nil {
			return conversation, protocol.Reject("invalid-params", "小助手的标题固定")
		}
		err = s.db.RenameConversation(ctx, conversation.ID, *input.Title)
	case "conversations.setPinned":
		if (conversation.PinnedAt != nil) == *input.Pinned {
			return s.conversationView(conversation), nil
		}
		err = s.db.SetConversationPinned(ctx, conversation.ID, *input.Pinned)
	}
	if err != nil {
		return conversation, err
	}
	s.broadcastConversation(ctx, conversation.ID)
	conversation, err = s.db.Conversation(ctx, conversation.ID)
	return s.conversationView(conversation), err
}

func (s *Server) stopChat(ctx context.Context, conn *daemon.Client, stage *chatSession) (store.Conversation, error) {
	return s.stopChatWithPolicy(ctx, conn, stage, stopAnyChat)
}

type chatStopPolicy int

const (
	stopAnyChat chatStopPolicy = iota
	stopIdleChat
	stopChatBetweenTurns
)

func (s *Server) stopChatWithPolicy(ctx context.Context, conn *daemon.Client, stage *chatSession, policy chatStopPolicy) (store.Conversation, error) {
	stage.mu.Lock()
	if stage.starting {
		stage.mu.Unlock()
		return store.Conversation{}, protocol.Reject("conversation-running", "conversation-running")
	}
	if !stage.exited {
		switch {
		case policy == stopIdleChat && (stage.activity() != "idle" || len(stage.chat.queue) != 0):
			stage.mu.Unlock()
			return store.Conversation{}, protocol.Reject("chat-busy", "the agent is still working")
		case policy == stopChatBetweenTurns && stage.activity() == "running":
			stage.mu.Unlock()
			return store.Conversation{}, protocol.Reject("worktree-in-use", "worktree-in-use")
		}
	}
	stage.stopping = true
	ended := stage.exited
	stage.mu.Unlock()
	if ended {
		return s.db.Conversation(ctx, stage.conversationID)
	}
	return s.waitForChatStop(ctx, conn, stage)
}

func (s *Server) waitForChatStop(ctx context.Context, conn *daemon.Client, stage *chatSession) (store.Conversation, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ref := map[string]any{"sessionId": stage.sessionID}
	if err := conn.Call(ctx, "kill", ref, nil); err != nil && err.Error() != "session-not-found" {
		return store.Conversation{}, err
	}
	force := time.NewTimer(2 * time.Second)
	defer force.Stop()
	for {
		select {
		case <-ctx.Done():
			return store.Conversation{}, ctx.Err()
		case <-stage.done:
			return s.db.Conversation(ctx, stage.conversationID)
		case <-force.C:
			ref["force"] = true
			if err := conn.Call(ctx, "kill", ref, nil); err != nil && err.Error() != "session-not-found" {
				return store.Conversation{}, err
			}
		}
	}
}

type conversationChatPage struct {
	Items     []chatItem `json:"items"`
	Before    *string    `json:"before"`
	Truncated bool       `json:"truncated,omitempty"`
}

type watchedChatPage struct {
	page  conversationChatPage
	watch *chatWatch
}

func (s *Server) conversationChatPage(ctx context.Context, input conversationInput) (conversationChatPage, error) {
	page := conversationChatPage{Items: []chatItem{}}
	stages, err := s.db.Stages(ctx, input.ID)
	if err != nil {
		return page, err
	}
	until := len(stages)
	if input.Before != "" {
		until = 0
		for until < len(stages) && stages[until].ID != input.Before {
			until++
		}
		if until == len(stages) {
			return page, protocol.Reject("stage-not-found", "no chat stage "+input.Before)
		}
	}
	var pages [][]chatItem
	count, limit := 0, 1000
	if input.Limit != nil {
		limit = *input.Limit
	}
	for until > 0 && (len(pages) == 0 || count < limit) {
		until--
		stage := stages[until]
		items, err := s.stageChatItems(ctx, stage)
		if err != nil {
			return page, err
		}
		pages = append(pages, items)
		count += len(items)
	}
	if input.Limit != nil {
		for len(pages) > 1 && count > limit {
			tail := pages[len(pages)-1]
			pages = pages[:len(pages)-1]
			count -= len(tail)
			until++
		}
		if len(pages) == 1 && count > limit {
			pages[0] = pages[0][count-limit:]
			page.Truncated = true
		}
	}
	if until > 0 {
		page.Before = &stages[until].ID
	}
	for i := len(pages) - 1; i >= 0; i-- {
		page.Items = append(page.Items, s.decorateUsageLimits(ctx, input.ID, s.decorateHelperCosts(ctx, pages[i]))...)
	}
	return page, nil
}

func (s *Server) stageChatItems(ctx context.Context, stage store.ConversationStage) ([]chatItem, error) {
	if stage.SessionID != nil {
		if value, found := s.chatSessions.Load(*stage.SessionID); found {
			active := value.(*chatSession)
			active.mu.Lock()
			items := active.chat.page()
			active.mu.Unlock()
			return items, nil
		}
	} else if snapshot, err := s.db.ImportedChat(ctx, stage.ID); err != nil {
		return nil, err
	} else if snapshot != nil {
		var items []chatItem
		err := json.Unmarshal(snapshot, &items)
		return items, err
	}
	chat := newChatDriver(stage.Agent, stage.ID)
	chat.providerModels = modelProviderCatalog(stage.Agent, stage.ProviderRoute)
	chat.offeredModes = chatPermissionModes(stage.Agent, stage.PlanOnly, false, false)
	_, err := readChatLog(s.chatLog(stage.ConversationID, stage.ID), chat)
	if err != nil || len(chat.order) != 0 {
		return chat.page(), err
	}
	// Earlier stages may have visible messages in SQLite after their wire log was removed.
	messages, err := s.db.StageChatHistory(ctx, stage.ID)
	if err != nil {
		return nil, err
	}
	for _, message := range messages {
		ref := strconv.FormatInt(message.Sequence, 10)
		switch message.Role {
		case "user":
			chat.put("u:history-"+ref, message.CreatedAt, chatItem{"kind": "user", "text": message.Text, "images": []chatImage{}})
		case "assistant":
			chat.put("m:history-"+ref, message.CreatedAt, chatItem{"kind": "assistant", "text": message.Text, "streaming": false})
		}
	}
	return chat.page(), nil
}
