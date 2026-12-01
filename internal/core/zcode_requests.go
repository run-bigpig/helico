package core

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"helico/internal/agents/jsonrpc"
	"helico/internal/daemon"
	"helico/internal/protocol"
)

func (c *chatDriver) zcodeAgentRequest(frame jsonrpc.Frame, at int64) []chatItem {
	id := jsonrpc.ID(frame.ID)
	if c.pending[id].ZCode || c.automatic[id].ID != nil {
		return nil
	}
	reply := jsonrpc.Frame{ID: frame.ID}
	switch frame.Method {
	case "session/requestRuntimePreferences":
		reply.Result = zcodeRuntimePreferences(c.zcode.directories)
	case "interaction/requestUserInput":
		return c.zcodeUserInput(frame, at)
	case "interaction/requestPermission":
		var request struct {
			SessionID, ToolCallID, ToolName, Reason string
			Options                                 []struct {
				Kind, Name, OptionID string
				Response             json.RawMessage
			}
		}
		if json.Unmarshal(frame.Params, &request) != nil || c.turnRef == "" || request.SessionID != c.zcode.session {
			reply.Result = zcodeRefusal("回合已结束")
			break
		}
		if (c.zcode.readOnly || slices.Equal(c.offeredModes, []string{"plan"})) && slices.Contains(zcodeEditTools, request.ToolName) {
			reply.Result = zcodeRefusal("此阶段只读，helico 已拒绝这次修改。")
			break
		}
		decisions := make(map[string]json.RawMessage)
		choices := []map[string]any{}
		tool, builtin := strings.CutPrefix(request.ToolName, "mcp__helico__")
		autoApprove := c.zcode.builtinMCP && builtin && slices.Contains(helicoMCPReadTools, tool)
		for _, option := range request.Options {
			if autoApprove && option.Kind == "allow_once" {
				var response struct {
					Decision          string
					PermissionUpdates []json.RawMessage
				}
				if json.Unmarshal(option.Response, &response) == nil && response.Decision == "allow" && len(response.PermissionUpdates) == 0 {
					reply.Result = option.Response
					c.automatic[id] = reply
					return nil
				}
			}
			decision := "allow"
			switch option.Kind {
			case "deny":
				decision = "deny"
			case "allow_always", "allowAlways":
				decision = "allowForSession"
			}
			if option.OptionID == "" || len(option.Response) == 0 {
				continue
			}
			if decisions[decision] == nil {
				decisions[decision] = option.Response
			}
			decisions[decision+":"+option.OptionID] = option.Response
			choices = append(choices, map[string]any{"id": option.OptionID, "label": option.Name, "decision": decision, "grants": []any{}})
		}
		c.pending[id] = chatApproval{ID: frame.ID, ZCode: true, Decisions: decisions}
		return []chatItem{c.put("a:"+id, at, chatItem{"kind": "approval", "requestId": id, "tool": request.ToolName, "title": request.ToolName,
			"detail": optionalText(request.Reason), "toolItemId": optionalText("tool:" + request.ToolCallID),
			"decisions": []string{"allow", "deny"}, "choices": choices, "resolution": nil})}
	default:
		reply.Error = &jsonrpc.Error{Code: -32601, Message: "helico does not handle " + frame.Method}
	}
	c.automatic[id] = reply
	return nil
}

func (c *chatDriver) zcodeUserInput(frame jsonrpc.Frame, at int64) []chatItem {
	id := jsonrpc.ID(frame.ID)
	var request struct {
		SessionID, ToolName, ToolCallID string
		Schema                          struct{ Interaction string }
		Input                           struct{ Plan string }
		Questions                       []protocol.DSHQuestion
	}
	if json.Unmarshal(frame.Params, &request) != nil || c.turnRef == "" ||
		request.SessionID != "" && request.SessionID != c.zcode.session {
		c.automatic[id] = jsonrpc.Frame{ID: frame.ID, Result: zcodeCancelInput()}
		return nil
	}
	if request.ToolName == "ExitPlanMode" || request.Schema.Interaction == "plan_approval" {
		return c.zcodePlan(frame.ID, request.ToolCallID, request.Input.Plan, at)
	}
	for i := range request.Questions {
		request.Questions[i].ID = request.Questions[i].Question
	}
	if !validDSHQuestions(request.Questions) {
		c.automatic[id] = jsonrpc.Frame{ID: frame.ID, Result: zcodeCancelInput()}
		return nil
	}
	c.pending[id] = chatApproval{ID: frame.ID, ZCode: true, ZCodeQuestion: true}
	return []chatItem{c.put("q:"+id, at, chatItem{
		"kind": "question", "requestId": id, "questions": request.Questions, "answers": nil, "resolution": nil,
	})}
}

func zcodeCancelInput() json.RawMessage {
	return encodeJSON(map[string]string{"action": "cancel"})
}

func (s *Server) answerZCodeQuestion(ctx context.Context, conn *daemon.Client, stage *chatSession, input conversationInput, approval chatApproval) error {
	var result map[string]any
	switch input.Decision {
	case "allow":
		questions, _ := stage.chat.items["q:"+input.RequestID]["questions"].([]protocol.DSHQuestion)
		if len(input.Answers) != len(questions) {
			return invalid("answers must match the questions in the request")
		}
		answers := make(map[string]string, len(questions))
		for _, question := range questions {
			values := input.Answers[question.ID]
			answer := strings.Join(values, ", ")
			if len(values) == 0 || len(values) > len(question.Options)+1 || !question.MultiSelect && len(values) != 1 ||
				strings.TrimSpace(answer) == "" || textLength(answer) > 4000 {
				return invalid("answers must match the questions in the request")
			}
			answers[question.ID] = answer
		}
		result = map[string]any{"action": "accept", "content": map[string]any{"answers": answers}}
	case "deny":
		if textLength(input.Message) > 2000 {
			return invalid("message may contain at most 2000 characters")
		}
		result = map[string]any{"action": "decline"}
		if reason := strings.TrimSpace(input.Message); reason != "" {
			result["reason"] = reason
		}
	default:
		return protocol.Reject("chat-option-invalid", "ZCode 未提供这个回答选项")
	}
	return s.sendCodex(ctx, conn, stage, jsonrpc.Frame{ID: approval.ID, Result: encodeJSON(result)}, "")
}

func (c *chatDriver) resolveZCodeQuestion(id string, raw json.RawMessage, at int64) []chatItem {
	var result struct {
		Action  string
		Content struct{ Answers map[string]string }
	}
	_ = json.Unmarshal(raw, &result)
	if result.Action != "accept" || len(result.Content.Answers) == 0 {
		return []chatItem{c.resolveApproval(id, "cancelled", at)}
	}
	item := c.resolveApproval(id, "answered", at)
	answers := make(map[string][]string, len(result.Content.Answers))
	questions, _ := item["questions"].([]protocol.DSHQuestion)
	for _, question := range questions {
		answer := result.Content.Answers[question.ID]
		answers[question.ID] = []string{answer}
		if question.MultiSelect {
			answers[question.ID] = strings.Split(answer, ", ")
		}
	}
	item["answers"] = answers
	return []chatItem{item}
}

func zcodeRefusal(reason string) json.RawMessage {
	return encodeJSON(map[string]string{"decision": "deny", "reason": reason})
}

func (s *Server) answerZCodePermission(ctx context.Context, conn *daemon.Client, stage *chatSession, input conversationInput, approval chatApproval) error {
	key := input.Decision
	if input.Choice != "" {
		key += ":" + input.Choice
	}
	result := approval.Decisions[key]
	if input.Decision == "deny" && (input.Choice == "" || result != nil) {
		reason := strings.TrimSpace(input.Message)
		if textLength(reason) > 2000 {
			return invalid("message may contain at most 2000 characters")
		}
		if reason == "" {
			reason = "用户拒绝了这次调用。"
		}
		result = zcodeRefusal(reason)
	}
	if result == nil {
		return protocol.Reject("chat-option-invalid", "ZCode 未提供这个审批选项")
	}
	return s.sendCodex(ctx, conn, stage, jsonrpc.Frame{ID: approval.ID, Result: result}, "")
}
