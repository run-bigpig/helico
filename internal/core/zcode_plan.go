package core

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"helico/internal/agents/jsonrpc"
	"helico/internal/daemon"
	"helico/internal/protocol"
	"helico/internal/store"
)

const zcodePlanSaved = "计划已保存到任务里，等它依赖的任务完成后再执行。现在不要实现，也不要再修改计划，回复一句确认即可。"

func (c *chatDriver) zcodePlan(rawID json.RawMessage, toolCallID, markdown string, at int64) []chatItem {
	id := jsonrpc.ID(rawID)
	if strings.TrimSpace(markdown) == "" {
		c.automatic[id] = jsonrpc.Frame{ID: rawID, Result: zcodeCancelInput()}
		return nil
	}
	c.pending[id] = chatApproval{ID: rawID, ZCode: true, Plan: true}
	var runModes []string
	if !c.zcode.readOnly {
		runModes = slices.DeleteFunc(slices.Clone(c.offeredModes), func(mode string) bool { return mode == "plan" || mode == "readOnly" })
	}
	decisions := []string{"deny"}
	if len(runModes) != 0 {
		decisions = []string{"allow", "allowForSession", "deny"}
	}
	var toolItemID *string
	if toolCallID != "" {
		toolItemID = optionalText("tool:" + toolCallID)
	}
	return []chatItem{c.put("a:"+id, at, chatItem{
		"kind": "approval", "requestId": id, "tool": "ExitPlanMode", "title": "计划",
		"detail": protocol.ClipText(markdown, 200_000), "toolItemId": toolItemID,
		"decisions": decisions, "runModes": runModes, "resolution": nil,
	})}
}

func zcodePlanReply(id json.RawMessage, answer string) jsonrpc.Frame {
	return jsonrpc.Frame{ID: id, Result: encodeJSON(map[string]any{
		"action": "accept", "content": map[string]string{"answer": answer},
	})}
}

func (c *chatDriver) resolveZCodePlan(id string, raw json.RawMessage, at int64) []chatItem {
	var result struct {
		Action  string
		Content struct{ Answer string }
	}
	_ = json.Unmarshal(raw, &result)
	switch {
	case result.Action == "accept" && result.Content.Answer == "approve":
		mode := "ask"
		if config := c.zcode.state.Config; config != nil {
			if selected := zcodePermissionMode(config.Mode, false); selected != "" && selected != "plan" {
				mode = selected
			}
		}
		resolution := "allowed"
		if mode != "ask" {
			resolution = "allowedForSession"
		}
		item := c.resolveApproval(id, resolution, at)
		item["mode"] = mode
		return []chatItem{item}
	case result.Action == "accept":
		return []chatItem{c.resolveApproval(id, "denied", at)}
	default:
		return []chatItem{c.resolveApproval(id, "cancelled", at)}
	}
}

func (s *Server) answerZCodePlan(ctx context.Context, conn *daemon.Client, stage *chatSession,
	conversation store.Conversation, input conversationInput, approval chatApproval) error {
	if stage.optionChanging {
		return protocol.Reject("chat-option-changing", "请等待 ZCode 确认配置变更")
	}
	if input.Decision == "deny" {
		note := strings.TrimSpace(input.Message)
		if textLength(note) > 2000 {
			return invalid("message may contain at most 2000 characters")
		}
		if note == "" {
			note = "请完善这个计划后再给我。"
		}
		return s.sendCodex(ctx, conn, stage, zcodePlanReply(approval.ID, "继续规划："+note), "")
	}
	if conversation.PlanOnly || conversation.WorkspaceReadOnly || stage.chat.zcode.readOnly {
		return protocol.Reject("plan-only", "此阶段只能规划，请先保存计划")
	}
	if input.Decision != "allow" && input.Decision != "allowForSession" {
		return invalid("invalid plan decision")
	}
	mode := input.Mode
	if mode == "" {
		mode = "ask"
		if input.Decision == "allowForSession" {
			mode = "acceptEdits"
		}
	}
	if mode == "plan" || mode == "readOnly" || !slices.Contains(stage.chat.offeredModes, mode) {
		return protocol.Reject("chat-option-invalid", "ZCode 不能在 "+mode+" 模式执行计划")
	}
	underlying := "build"
	if config := stage.chat.zcode.state.Config; config != nil && config.Mode != "" && config.Mode != "plan" {
		underlying = config.Mode
	}
	if underlying != zcodeModes[mode] {
		stage.optionChanging = true
		stage.mu.Unlock()
		switchCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := s.switchZCodeMode(switchCtx, conn, stage, mode)
		cancel()
		stage.mu.Lock()
		stage.optionChanging = false
		if err != nil {
			return err
		}
	}
	if pending := stage.chat.pending[input.RequestID]; !pending.ZCode || !pending.Plan || stage.stopping || stage.exited {
		return protocol.Reject("chat-request-gone", "这个请求已结束")
	}
	if conversation.TaskID != nil {
		markdown, _ := stage.chat.items["a:"+input.RequestID]["detail"].(string)
		if _, err := s.keepTaskPlan(ctx, *conversation.TaskID, stage.chat.stageID, input.RequestID, conversation.Agent, markdown, true); err != nil {
			return err
		}
	}
	if err := s.sendCodex(ctx, conn, stage, zcodePlanReply(approval.ID, "approve"), ""); err != nil {
		return err
	}
	return s.saveLiveChatOptions(ctx, stage, chatRecord{Dir: "option", At: time.Now().UnixMilli(), Option: "permissionMode", Value: mode})
}
