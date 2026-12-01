package core

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"helico/internal/agents/jsonrpc"
	"helico/internal/protocol"
	"helico/internal/store"
)

type agentToolScope struct{ conversationID, stageID string }
type dshGrant struct{ digest, turn string }

func (c *chatDriver) dshModes() []string {
	if !c.dshModeControl {
		if slices.Equal(c.offeredModes, []string{"plan"}) {
			return c.offeredModes
		}
		return []string{"readOnly"}
	}
	modes := c.offeredModes
	if len(c.references) != 0 && slices.Contains(modes, "bypass") {
		modes = slices.DeleteFunc(slices.Clone(modes), func(mode string) bool { return mode == "bypass" })
	}
	return modes
}

func (s *Server) dshInteraction(ctx context.Context, c *client, method string, raw json.RawMessage) (protocol.DSHInteractionResult, error) {
	var result protocol.DSHInteractionResult
	var input protocol.DSHInteraction
	if json.Unmarshal(raw, &input) != nil || !channelUUID(input.RequestID) {
		return result, invalid("invalid DSH interaction request")
	}
	conversation, stage, err := s.lockDSHToolStage(ctx, c)
	if err != nil {
		return result, err
	}
	result.Outcome = "cancelled"
	if stage == nil {
		return result, nil
	}
	defer stage.mu.Unlock()
	id, itemKey := "helico:dsh-question:"+input.RequestID, "q:"
	ask := chatAsk{Kind: "dsh-question", Questions: input.Questions}
	if method == "dshTools.reviewPlan" {
		id, itemKey = "helico:dsh-plan:"+input.RequestID, "a:"
		ask = chatAsk{Kind: "dsh-plan", Detail: strings.TrimSpace(input.Plan)}
		title, _, _ := strings.Cut(ask.Detail, "\n")
		ask.Title = protocol.ClipText(strings.TrimSpace(strings.TrimLeft(title, "#")), 200)
		if !conversation.PlanOnly && !conversation.WorkspaceReadOnly && stage.chat.dshModeControl {
			ask.RunModes = []string{"acceptEdits"}
		}
	} else if method == "dshTools.approveFile" {
		id, itemKey = "helico:dsh-file:"+input.RequestID, "a:"
		ask = chatAsk{Kind: "dsh-file"}
	} else if method == "dshTools.approveCommand" {
		id, itemKey = "helico:dsh-command:"+input.RequestID, "a:"
		ask = chatAsk{Kind: "dsh-command"}
	} else if method == "dshTools.approveMCP" {
		id, itemKey = "helico:dsh-mcp:"+input.RequestID, "a:"
		if !input.Cancel {
			mode, approval, err := s.prepareDSHMCPApproval(conversation, stage, input.MCP)
			if err != nil {
				return result, err
			}
			if mode != "ask" && stage.chat.items[itemKey+id] == nil {
				result.Outcome = "allowed"
				return result, nil
			}
			ask = approval
		}
	}
	if item := stage.chat.items[itemKey+id]; item != nil {
		switch item["resolution"] {
		case "answered":
			result.Outcome = "answered"
			result.Answers, _ = item["answers"].(map[string][]string)
		case "allowed", "denied":
			if method == "dshTools.approveMCP" {
				if input.Cancel {
					return result, nil
				}
				grant := stage.chat.dshGrants[id]
				if grant.turn != stage.chat.turnRef || grant.digest != ask.Digest {
					return result, protocol.Reject("mcp-approval-required", "this MCP call needs a matching one-time approval")
				}
				if item["resolution"] == "allowed" {
					records := []chatRecord{{Dir: "dsh-mcp-use", At: time.Now().UnixMilli(), RequestID: id}}
					if err := appendChatRecords(stage.logPath, records); err != nil {
						return result, err
					}
					if err := s.applyChatRecords(ctx, stage, records); err != nil {
						return result, err
					}
				}
			}
			if stage.optionsPending {
				if err := s.persistChatOptions(ctx, stage); err != nil {
					return result, err
				}
			}
			result.Outcome, _ = item["resolution"].(string)
			result.Message = stage.chat.dshPlanReplies[id]
		case nil:
			if input.Cancel {
				if err := s.recordDSHAnswer(ctx, stage, id, "cancelled", nil, ""); err != nil {
					return result, err
				}
				go s.broadcastConversation(s.ctx, stage.conversationID)
				return result, nil
			}
			result.Outcome = "pending"
		}
		return result, nil
	}
	if input.Cancel {
		return result, nil
	}
	if ask.Kind == "dsh-file" {
		if input.File == nil {
			return result, invalid("the file change is required")
		}
		bypass, approval, err := prepareDSHFileApproval(conversation, stage, *input.File)
		if err != nil {
			return result, err
		}
		if bypass {
			result.Outcome = "allowed"
			return result, nil
		}
		ask = approval
	}
	if ask.Kind == "dsh-command" {
		bypass, approval, err := prepareDSHCommandApproval(conversation, stage, input.Command)
		if err != nil {
			return result, err
		}
		if bypass {
			result.Outcome = "allowed"
			return result, nil
		}
		ask = approval
	}
	switch {
	case ask.Kind == "dsh-plan" && stage.chat.permission != "plan":
		return result, protocol.Reject("chat-option-invalid", "this stage is outside plan mode")
	case ask.Kind == "dsh-plan" && (ask.Detail == "" || textLength(ask.Detail) > 100000):
		return result, invalid("a DSH plan must contain 1–100000 characters")
	case ask.Kind == "dsh-question" && !validDSHQuestions(input.Questions):
		return result, invalid("invalid DSH questions")
	}
	record := chatRecord{Dir: "ask", At: time.Now().UnixMilli(), RequestID: id,
		Ask: &ask}
	if err := appendChatRecords(stage.logPath, []chatRecord{record}); err != nil {
		return result, err
	}
	if err := s.applyChatRecords(ctx, stage, []chatRecord{record}); err != nil {
		return result, err
	}
	go s.broadcastConversation(s.ctx, stage.conversationID)
	result.Outcome = "pending"
	return result, nil
}

// A live turn and its permission mode stay fixed for the duration of a tool call.
func (s *Server) lockDSHToolStage(ctx context.Context, c *client) (store.Conversation, *chatSession, error) {
	conversation, stage, err := s.lockDSHStage(ctx, c)
	if stage != nil && stage.chat.turnRef == "" {
		stage.mu.Unlock()
		return conversation, nil, err
	}
	return conversation, stage, err
}

func (s *Server) lockDSHStage(ctx context.Context, c *client) (store.Conversation, *chatSession, error) {
	if c == nil || c.dshTools.Load() == nil {
		return store.Conversation{}, nil, protocol.Reject("dsh-tool-scope", "DSH tools require a scoped connection")
	}
	return s.lochelicoToolStage(ctx, c.dshTools.Load(), "dsh")
}

func (s *Server) lochelicoToolStage(ctx context.Context, scope *agentToolScope, agent string) (store.Conversation, *chatSession, error) {
	if _, err := s.readyDaemon(ctx); err != nil {
		return store.Conversation{}, nil, err
	}
	conversation, err := s.db.Conversation(ctx, scope.conversationID)
	if err != nil {
		return conversation, nil, err
	}
	if conversation.Agent != agent || string(conversation.Channel) != "null" {
		return conversation, nil, protocol.Reject(agent+"-tool-scope", "this conversation cannot use the requested agent tools")
	}
	if conversation.SessionID == nil {
		return conversation, nil, nil
	}
	value, active := s.chatSessions.Load(*conversation.SessionID)
	if !active {
		return conversation, nil, nil
	}
	stage := value.(*chatSession)
	stage.mu.Lock()
	if stage.chat.stageID != scope.stageID || stage.exited || stage.stopping {
		stage.mu.Unlock()
		return conversation, nil, nil
	}
	return conversation, stage, nil
}

const dshJobNoticePrefix = "dsh-job:"

func (s *Server) dshJobFinished(ctx context.Context, c *client, raw json.RawMessage) error {
	var notice protocol.DSHJobNotice
	if json.Unmarshal(raw, &notice) != nil || !channelUUID(notice.ID) ||
		notice.Shell != "bash" && notice.Shell != "pwsh" ||
		!slices.Contains([]string{"completed", "killed", "failed"}, notice.Status) ||
		notice.Label == "" || textLength(notice.Label) > 200 || textLength(notice.Detail) > 400 ||
		notice.Output != nil && len(notice.Text()) > protocol.DSHJobInlineNoticeLimit {
		return invalid("invalid DSH background job notice")
	}
	_, stage, err := s.lockDSHStage(ctx, c)
	if stage == nil || err != nil {
		return err
	}
	defer stage.mu.Unlock()
	ref := dshJobNoticePrefix + notice.ID
	if stage.chat.items[ref] != nil {
		return nil
	}
	if !slices.ContainsFunc(stage.chat.queue, func(entry chatQueued) bool { return entry.Ref == ref }) {
		text := notice.Text()
		if err := s.recordChatQueue(ctx, stage, chatRecord{Ref: ref, Text: &text}); err != nil {
			return err
		}
	}
	if stage.source != nil {
		return s.pumpChatQueue(ctx, stage.source, stage)
	}
	return nil
}

func validDSHQuestions(questions []protocol.DSHQuestion) bool {
	if len(questions) < 1 || len(questions) > 10 {
		return false
	}
	seen := make(map[string]bool, len(questions))
	for i := range questions {
		question := &questions[i]
		if strings.TrimSpace(question.ID) == "" || seen[question.ID] || textLength(question.ID) > 200 ||
			strings.TrimSpace(question.Question) == "" || textLength(question.Question) > 4000 ||
			textLength(question.Header) > 200 || len(question.Options) > 20 {
			return false
		}
		seen[question.ID] = true
		if question.Options == nil {
			question.Options = []protocol.DSHQuestionOption{}
		}
		labels := make(map[string]bool, len(question.Options))
		for _, option := range question.Options {
			if strings.TrimSpace(option.Label) == "" || labels[option.Label] || textLength(option.Label) > 400 ||
				option.Description != nil && textLength(*option.Description) > 2000 {
				return false
			}
			labels[option.Label] = true
		}
	}
	return true
}

func (s *Server) answerDSHQuestion(ctx context.Context, stage *chatSession, input conversationInput) error {
	if input.Decision == "deny" {
		return s.recordDSHAnswer(ctx, stage, input.RequestID, "cancelled", nil, "")
	}
	if input.Decision != "allow" {
		return protocol.Reject("chat-option-invalid", "this request does not offer that decision")
	}
	questions, _ := stage.chat.items["q:"+input.RequestID]["questions"].([]protocol.DSHQuestion)
	if len(input.Answers) != len(questions) {
		return invalid("answers must match the questions in the request")
	}
	for _, question := range questions {
		values := input.Answers[question.ID]
		if len(values) == 0 || len(values) > 21 || strings.TrimSpace(strings.Join(values, "\n")) == "" ||
			textLength(strings.Join(values, "\n")) > 4000 {
			return invalid("answers must match the questions in the request")
		}
	}
	return s.recordDSHAnswer(ctx, stage, input.RequestID, "answered", input.Answers, "")
}

func (s *Server) answerDSHPlan(ctx context.Context, stage *chatSession, conversation store.Conversation, input conversationInput) error {
	if input.Decision == "allow" || input.Decision == "allowForSession" {
		if conversation.PlanOnly || conversation.WorkspaceReadOnly || !stage.chat.dshModeControl {
			return protocol.Reject("plan-only", "this stage may only plan")
		}
		const mode = "acceptEdits"
		if stage.chat.permission != "plan" || input.Mode != "" && input.Mode != mode {
			return protocol.Reject("chat-option-invalid", "DeepSeek Harness carries out approved plans in automatic mode")
		}
		if conversation.TaskID != nil {
			markdown, _ := stage.chat.items["a:"+input.RequestID]["detail"].(string)
			if _, err := s.keepTaskPlan(ctx, *conversation.TaskID, stage.chat.stageID, input.RequestID, conversation.Agent, markdown, true); err != nil {
				return err
			}
		}
		message := "The user approved the plan. Automatic workspace editing is active. Carry out the approved plan now."
		records := []chatRecord{{Dir: "answer", At: time.Now().UnixMilli(), RequestID: input.RequestID,
			Resolution: "allowed", Text: &message, Value: mode}}
		if err := appendChatRecords(stage.logPath, records); err != nil {
			return err
		}
		stage.optionsPending = true
		return s.applyChatRecords(ctx, stage, records)
	}
	if input.Decision != "deny" {
		return invalid("invalid DSH plan decision")
	}
	message := strings.TrimSpace(input.Message)
	if textLength(message) > 2000 {
		return invalid("message may contain at most 2000 characters")
	}
	if message == "" {
		message = "Keep planning. Review and revise the plan before presenting it again."
	}
	return s.recordDSHAnswer(ctx, stage, input.RequestID, "denied", nil, message)
}

func (s *Server) recordDSHAnswer(ctx context.Context, stage *chatSession, id, outcome string, answers map[string][]string, message string) error {
	records := []chatRecord{{Dir: "answer", At: time.Now().UnixMilli(), RequestID: id,
		Resolution: outcome, Answers: answers, Text: optionalText(message)}}
	if err := appendChatRecords(stage.logPath, records); err != nil {
		return err
	}
	return s.applyChatRecords(ctx, stage, records)
}

func dshLegacyKey(id json.RawMessage) string {
	if len(id) != 0 && id[0] == '"' {
		return "string:" + jsonrpc.ID(id)
	}
	return "number:" + string(id)
}

func (c *chatDriver) applyDSHLegacyRequest(frame jsonrpc.Frame, at int64) []chatItem {
	var params struct {
		SessionID, Title, Name, Plan string
		Questions                    []struct {
			ID, Prompt    string
			AllowMultiple bool
			Options       []protocol.DSHQuestionOption
		}
	}
	id := dshLegacyKey(frame.ID)
	if _, exists := c.pending[id]; exists || json.Unmarshal(frame.Params, &params) != nil ||
		params.SessionID != "" && c.threadID != "" && params.SessionID != c.threadID {
		return nil
	}
	if frame.Method == "_helico/plan" && strings.TrimSpace(params.Plan) != "" {
		if params.Name == "" {
			params.Name = "DeepSeek Harness 计划"
		}
		c.pending[id] = chatApproval{Plan: true, DSHLegacy: true}
		return []chatItem{c.put("a:"+id, at, chatItem{
			"kind": "approval", "requestId": id, "tool": "plan", "title": params.Name, "detail": params.Plan,
			"decisions": []string{"allow", "deny"}, "resolution": nil,
		})}
	}
	if frame.Method != "_helico/question" || len(params.Questions) == 0 {
		return nil
	}
	questions := make([]protocol.DSHQuestion, 0, len(params.Questions))
	for _, question := range params.Questions {
		if question.Options == nil {
			question.Options = []protocol.DSHQuestionOption{}
		}
		questions = append(questions, protocol.DSHQuestion{ID: question.ID, Header: params.Title,
			Question: question.Prompt, MultiSelect: question.AllowMultiple, Options: question.Options})
	}
	c.pending[id] = chatApproval{DSHQuestion: true, DSHLegacy: true}
	return []chatItem{c.put("q:"+id, at, chatItem{
		"kind": "question", "requestId": id, "questions": questions, "answers": nil, "resolution": nil,
	})}
}

func (c *chatDriver) resolveDSHLegacyRequest(frame jsonrpc.Frame, at int64) []chatItem {
	id := dshLegacyKey(frame.ID)
	pending := c.pending[id]
	var result struct {
		Outcome struct {
			Outcome string
			Answers []struct {
				QuestionID        string
				SelectedOptionIDs []string
			}
		}
	}
	_ = json.Unmarshal(frame.Result, &result)
	resolution := "cancelled"
	switch {
	case pending.DSHQuestion && result.Outcome.Outcome == "answered":
		resolution = "answered"
	case pending.Plan && result.Outcome.Outcome == "accepted":
		resolution = "allowed"
	case pending.Plan && result.Outcome.Outcome == "rejected":
		resolution = "denied"
	}
	item := c.resolveApproval(id, resolution, at)
	if resolution == "answered" {
		answers := make(map[string][]string, len(result.Outcome.Answers))
		for _, answer := range result.Outcome.Answers {
			answers[answer.QuestionID] = answer.SelectedOptionIDs
		}
		item["answers"] = answers
	}
	if resolution == "allowed" {
		item["mode"] = "acceptEdits"
	}
	return []chatItem{item}
}
