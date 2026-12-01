package core

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/agents/claude"
	"helico/internal/daemon"
	"helico/internal/protocol"
	"helico/internal/store"
)

const savedTaskPlanNote = "计划已保存到任务里，等它依赖的任务完成后再执行。现在不要实现，也不要再修改计划，回复一句确认即可。"

func (s *Server) respondToCodexPlan(ctx context.Context, conn *daemon.Client, stage *chatSession,
	conversation store.Conversation, input conversationInput) error {
	text, mode := "按这个计划开始执行。", input.Mode
	switch input.Decision {
	case "deny":
		note := strings.TrimSpace(input.Message)
		if textLength(note) > 2000 {
			return invalid("message may contain at most 2000 characters")
		}
		if note == "" {
			note = "请完善这个计划后再给我。"
		}
		text, mode = "继续规划："+note, "plan"
	case "allow", "allowForSession":
		if conversation.PlanOnly || conversation.WorkspaceReadOnly {
			return protocol.Reject("plan-only", "this stage may only plan")
		}
		if mode == "" {
			mode = "ask"
			if input.Decision == "allowForSession" {
				mode = "acceptEdits"
			}
		}
		if mode == "plan" {
			return protocol.Reject("chat-option-invalid", "choose a permission mode to carry out the plan")
		}
	default:
		return invalid("invalid plan decision")
	}
	item := stage.chat.items["a:"+input.RequestID]
	markdown, _ := item["detail"].(string)
	if err := s.sendChatTurnWithMode(ctx, conn, stage, conversation, text, input.scheduledRef, mode, nil); err != nil {
		return err
	}
	if err := s.db.SetConversationPermissionMode(ctx, conversation.ID, mode); err != nil {
		return err
	}
	if conversation.TaskID != nil && input.Decision != "deny" && markdown != "" {
		_, err := s.keepTaskPlan(ctx, *conversation.TaskID, stage.chat.stageID, input.RequestID, conversation.Agent, markdown, true)
		return err
	}
	return nil
}

func (s *Server) keepTaskPlan(ctx context.Context, taskID, stageID, requestID, agent, markdown string, approved bool) (protocol.Task, error) {
	task, err := s.db.SaveTask(ctx, taskID, false, func(current *protocol.Task, _ func(string) (protocol.Task, error)) error {
		current.Plan = encodeJSON(map[string]any{
			"markdown": markdown, "agent": agent, "approved": approved,
			"stageId": stageID, "requestId": requestID, "createdAt": time.Now().UnixMilli(),
		})
		return nil
	})
	if err == nil {
		s.taskChanged(task)
	}
	return task, err
}

func (s *Server) saveTaskPlan(ctx context.Context, task protocol.Task, raw map[string]json.RawMessage) (protocol.Task, error) {
	if task.Status != protocol.Pending {
		return task, protocol.Reject("not-pending", "not-pending")
	}
	if task.ConversationID == nil {
		return task, protocol.Reject("no-chat", "no-chat")
	}
	var stageID, requestID string
	if json.Unmarshal(raw["stageId"], &stageID) != nil || len(stageID) != 36 || uuid.Validate(stageID) != nil ||
		json.Unmarshal(raw["requestId"], &requestID) != nil || requestID == "" || textLength(requestID) > 200 {
		return task, invalid("valid stageId and requestId are required")
	}
	conversation, err := s.db.Conversation(ctx, *task.ConversationID)
	if err != nil {
		return task, err
	}
	stages, err := s.db.Stages(ctx, conversation.ID)
	if err != nil {
		return task, err
	}
	var target *store.ConversationStage
	for i := range stages {
		if stages[i].ID == stageID {
			target = &stages[i]
			break
		}
	}
	if target == nil {
		return task, protocol.Reject("stage-not-found", "no stage "+stageID)
	}
	if !target.PlanOnly {
		return task, protocol.Reject("not-planning", "only a stage that may only plan keeps its plan for later")
	}
	var conn *daemon.Client
	if target.EndedAt == nil && target.SessionID != nil {
		conn, err = s.readyDaemon(ctx)
		if err != nil {
			return task, err
		}
	}
	items, err := s.stageChatItems(ctx, *target)
	if err != nil {
		return task, err
	}
	markdown := ""
	for _, item := range items {
		if item["kind"] == "approval" && (item["tool"] == "plan" || item["tool"] == "ExitPlanMode" || item["tool"] == cursorPlanMethod) && item["requestId"] == requestID {
			markdown, _ = item["detail"].(string)
			break
		}
	}
	if strings.TrimSpace(markdown) == "" {
		return task, protocol.Reject("chat-request-gone", "no such plan")
	}
	saved := false
	if conn != nil {
		if active, found := s.chatSessions.Load(*target.SessionID); found {
			stage := active.(*chatSession)
			stage.mu.Lock()
			if pending := stage.chat.pending[requestID]; pending.DSHPlan {
				const savedNotice = "The plan is saved to the task for later. The tasks it depends on are still unfinished. Do not implement or revise it now. Reply with one short confirmation and end the turn."
				task, err = s.keepTaskPlan(ctx, task.ID, stageID, requestID, target.Agent, markdown, false)
				if err == nil {
					saved = true
					err = s.recordDSHAnswer(ctx, stage, requestID, "denied", nil, savedNotice)
				}
			} else if pending.Plan && pending.ZCode {
				task, err = s.keepTaskPlan(ctx, task.ID, stageID, requestID, target.Agent, markdown, false)
				if err == nil {
					saved = true
					err = s.sendCodex(ctx, conn, stage, zcodePlanReply(pending.ID, zcodePlanSaved), "")
				}
			} else if pending.Plan && (pending.ACP != nil || pending.CursorMethod == cursorPlanMethod) {
				task, err = s.keepTaskPlan(ctx, task.ID, stageID, requestID, target.Agent, markdown, false)
				if err == nil {
					saved = true
					if pending.CursorMethod == cursorPlanMethod {
						err = s.sendCodex(ctx, conn, stage, cursorOutcome(pending.ID, "cancelled", nil), "")
					}
				}
				if err == nil {
					frame := acpRequest("", "session/cancel", map[string]string{"sessionId": stage.chat.threadID})
					err = s.sendCodex(ctx, conn, stage, frame, "")
				}
			} else if pending.Plan && pending.Claude != nil {
				const saved = "The plan is saved to the task for later: the tasks it builds on are not done yet. Do not implement it or revise it now. Reply with one short line and end your turn."
				reply := claude.Reply(requestID, "success", claude.Deny(saved, ""))
				err = s.sendChatFrame(ctx, conn, stage, reply, nil, "", nil, nil)
			} else if pending.Plan {
				err = s.sendChatTurnWithMode(ctx, conn, stage, conversation, savedTaskPlanNote, "", "plan", nil)
			}
			stage.mu.Unlock()
			if err != nil {
				return task, err
			}
			s.broadcastConversation(ctx, conversation.ID)
		}
	}
	if saved {
		return task, nil
	}
	return s.keepTaskPlan(ctx, task.ID, stageID, requestID, target.Agent, markdown, false)
}
