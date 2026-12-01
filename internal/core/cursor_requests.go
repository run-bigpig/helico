package core

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"helico/internal/agents/jsonrpc"
	"helico/internal/daemon"
	"helico/internal/protocol"
	"helico/internal/store"
)

const cursorQuestionMethod = "cursor/ask_question"
const cursorPlanMethod = "cursor/create_plan"
const cursorPlanPrompt = "已确认上述计划，请在 Agent 模式按计划开始执行。先检查哪些步骤已经完成，避免重复操作。"

type cursorAnswer struct {
	QuestionID        string   `json:"questionId"`
	SelectedOptionIDs []string `json:"selectedOptionIds"`
}

func cursorOutcome(id json.RawMessage, outcome string, answers []cursorAnswer) jsonrpc.Frame {
	result := map[string]any{"outcome": outcome}
	if answers != nil {
		result["answers"] = answers
	}
	return jsonrpc.Frame{JSONRPC: "2.0", ID: id, Result: encodeJSON(map[string]any{"outcome": result})}
}

func (c *chatDriver) cursorRequest(frame jsonrpc.Frame, at int64) []chatItem {
	id := string(frame.ID)
	switch frame.Method {
	case "cursor/task":
		c.automatic[id] = jsonrpc.Frame{JSONRPC: "2.0", ID: frame.ID, Result: encodeJSON(map[string]any{})}
		return nil
	case cursorQuestionMethod, cursorPlanMethod:
		if c.turnRef == "" {
			c.automatic[id] = cursorOutcome(frame.ID, "cancelled", nil)
			return nil
		}
	}
	var request struct {
		ToolCallID, Name, Plan, Title, SessionID string
		Questions                                []struct {
			ID, Prompt    string
			AllowMultiple bool
			Options       []protocol.DSHQuestionOption
		}
	}
	if json.Unmarshal(frame.Params, &request) != nil {
		c.automatic[id] = jsonrpc.Frame{JSONRPC: "2.0", ID: frame.ID, Error: &jsonrpc.Error{Code: -32602, Message: "invalid Cursor request"}}
		return nil
	}
	if request.SessionID != "" && request.SessionID != c.threadID && c.acp.cursorChildren[request.SessionID] == nil {
		c.automatic[id] = cursorOutcome(frame.ID, "cancelled", nil)
		return nil
	}
	approval := chatApproval{ID: frame.ID, CursorMethod: frame.Method}
	if frame.Method == cursorPlanMethod {
		if strings.TrimSpace(request.Plan) == "" {
			c.automatic[id] = cursorOutcome(frame.ID, "rejected", nil)
			return nil
		}
		approval.Plan = true
		c.pending[id] = approval
		var toolID *string
		if request.ToolCallID != "" {
			toolID = optionalText("tool:" + request.ToolCallID)
		}
		return []chatItem{c.put("a:"+id, at, chatItem{"kind": "approval", "requestId": id, "tool": cursorPlanMethod, "title": request.Name,
			"detail": protocol.ClipText(request.Plan, 200_000), "toolItemId": toolID, "resolution": nil,
			"decisions": []string{"allow", "deny"}, "runModes": []string{"ask"}})}
	}
	questions := make([]protocol.DSHQuestion, 0, len(request.Questions))
	for _, question := range request.Questions {
		options := question.Options
		if options == nil {
			options = []protocol.DSHQuestionOption{}
		}
		questions = append(questions, protocol.DSHQuestion{ID: question.ID, Header: request.Title,
			Question: question.Prompt, Options: options, MultiSelect: question.AllowMultiple})
	}
	if len(questions) == 0 {
		c.automatic[id] = cursorOutcome(frame.ID, "cancelled", nil)
		return nil
	}
	c.pending[id] = approval
	return []chatItem{c.put("q:"+id, at, chatItem{"kind": "question", "requestId": id,
		"questions": questions, "answers": nil, "resolution": nil})}
}

func (c *chatDriver) resolveCursorRequest(frame jsonrpc.Frame, approval chatApproval, at int64) []chatItem {
	var result struct {
		Outcome struct {
			Outcome string
			Answers []cursorAnswer
		}
	}
	_ = json.Unmarshal(frame.Result, &result)
	resolution := "cancelled"
	switch result.Outcome.Outcome {
	case "accepted":
		resolution = "allowed"
	case "rejected":
		resolution = "denied"
	case "answered":
		resolution = "answered"
	}
	item := c.resolveApproval(string(frame.ID), resolution, at)
	if resolution == "answered" {
		answers := make(map[string][]string, len(result.Outcome.Answers))
		for _, answer := range result.Outcome.Answers {
			answers[answer.QuestionID] = answer.SelectedOptionIDs
		}
		item["answers"] = answers
	}
	if approval.Plan && resolution == "allowed" {
		item["mode"] = "ask"
		idType := "number:"
		if strings.HasPrefix(string(frame.ID), `"`) {
			idType = "string:"
		}
		ref := "cursor-plan:" + c.stageID + ":" + idType + jsonrpc.ID(frame.ID)
		c.acp.cursorPlanRef = ref
		c.enqueue(chatQueued{Ref: ref, Text: cursorPlanPrompt})
		last := c.queue[len(c.queue)-1]
		copy(c.queue[1:], c.queue[:len(c.queue)-1])
		c.queue[0] = last
	}
	return []chatItem{item}
}

func (c *chatDriver) dropCursorPlan() {
	if ref := c.acp.cursorPlanRef; ref != "" {
		c.dropQueued(ref)
		c.acp.cursorPlanRef = ""
	}
}

func (s *Server) answerCursorRequest(ctx context.Context, conn *daemon.Client, stage *chatSession,
	conversation store.Conversation, input conversationInput, approval chatApproval) error {
	if approval.CursorMethod == cursorQuestionMethod {
		if input.Decision == "deny" {
			return s.sendCodex(ctx, conn, stage, cursorOutcome(approval.ID, "cancelled", nil), "")
		}
		questions, _ := stage.chat.items["q:"+input.RequestID]["questions"].([]protocol.DSHQuestion)
		if input.Decision != "allow" || len(input.Answers) != len(questions) {
			return invalid("answers must match the questions in the request")
		}
		answers := make([]cursorAnswer, 0, len(questions))
		for _, question := range questions {
			selected := input.Answers[question.ID]
			if len(selected) == 0 || len(selected) > 21 {
				return invalid("answers must match the questions in the request")
			}
			for _, value := range selected {
				if strings.TrimSpace(value) == "" || textLength(value) > 4000 {
					return invalid("invalid Cursor answer")
				}
			}
			answers = append(answers, cursorAnswer{QuestionID: question.ID, SelectedOptionIDs: selected})
		}
		return s.sendCodex(ctx, conn, stage, cursorOutcome(approval.ID, "answered", answers), "")
	}
	if input.Decision == "deny" {
		if stage.optionChanging {
			return protocol.Reject("chat-option-changing", "请等待 Cursor 确认配置变更")
		}
		return s.sendCodex(ctx, conn, stage, cursorOutcome(approval.ID, "rejected", nil), "")
	}
	if conversation.PlanOnly || conversation.WorkspaceReadOnly {
		return protocol.Reject("plan-only", "此阶段只能规划，请先保存计划")
	}
	if input.Decision != "allow" && input.Decision != "allowForSession" || input.Mode != "" && input.Mode != "ask" {
		return protocol.Reject("chat-option-invalid", "Cursor 的计划只能在 Agent 模式执行")
	}
	if stage.optionChanging {
		return protocol.Reject("chat-option-changing", "请等待 Cursor 确认配置变更")
	}
	frame, needed, err := stage.chat.acpOption("permissionMode", "ask")
	if err != nil {
		return err
	}
	if needed {
		stage.optionChanging = true
		stage.mu.Unlock()
		modeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		_, err = s.callCodex(modeCtx, conn, stage, frame)
		cancel()
		stage.mu.Lock()
		stage.optionChanging = false
		if err != nil {
			return err
		}
	}
	if stage.stopping || stage.exited || stage.chat.pending[input.RequestID].CursorMethod != cursorPlanMethod {
		return protocol.Reject("chat-request-gone", "这个请求已结束")
	}
	if stage.chat.permission != "ask" {
		return protocol.Reject("chat-option-invalid", "Cursor 未确认切换到 Agent 模式")
	}
	if err := s.db.SetConversationPermissionMode(ctx, conversation.ID, "ask"); err != nil {
		return err
	}
	if conversation.TaskID != nil {
		markdown, _ := stage.chat.items["a:"+input.RequestID]["detail"].(string)
		if _, err := s.keepTaskPlan(ctx, *conversation.TaskID, stage.chat.stageID, input.RequestID, conversation.Agent, markdown, true); err != nil {
			return err
		}
	}
	return s.sendCodex(ctx, conn, stage, cursorOutcome(approval.ID, "accepted", nil), "")
}
