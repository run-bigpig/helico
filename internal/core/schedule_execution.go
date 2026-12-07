package core

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"

	"helico/internal/daemon"
	"helico/internal/protocol"
	"helico/internal/store"
)

const scheduledUnattendedNote = "这是我预约的无人值守运行，现在没有人能回答你：不要停下来等我确认，直接做下去；做完后运行相关的检查和测试，总结做了什么、还有什么没做。遇到必须由我决定的问题，写清楚问题和你的建议后停下。"
const scheduledContinueText = "I hit my usage limit while you were working, but it has reset now. Please continue from where you left off."

func (s *Server) fireScheduledRun(ctx context.Context, run store.ScheduledRun) (*string, error) {
	target := scheduleTarget(run)
	if target.Kind != "task" && target.Kind != "conversation" && target.Kind != "resume" && target.Kind != "routine" {
		return nil, protocol.Reject("schedule-target-invalid", "unknown schedule target")
	}

	mode := "acceptEdits"
	if target.Kind != "resume" {
		s.chatSettingsMu.Lock()
		settings, _, err := loadChatSettings(filepath.Join(s.dataHome, "chat-settings.json"))
		s.chatSettingsMu.Unlock()
		if err != nil {
			return nil, err
		}
		mode = settings.UnattendedMode
	}
	if target.Kind == "routine" {
		return s.fireRoutine(ctx, run, target.RoutineID, mode)
	}
	if target.Kind == "task" {
		task, err := s.db.Task(ctx, target.TaskID)
		if err != nil {
			return nil, err
		}
		if err := checkTaskSchedule(task); err != nil {
			return nil, err
		}
		if target.AfterDependencies && (!task.AutoRun || len(task.DependsOn) == 0) {
			return nil, protocol.Reject("auto-run-cancelled", "auto-run-cancelled")
		}
		var launch taskChatOptions
		_ = json.Unmarshal(task.Launch, &launch)
		if task.ConversationID != nil {
			conversation, err := s.db.Conversation(ctx, *task.ConversationID)
			if err != nil {
				return nil, err
			}
			if conversation.AuthenticationAgent == *task.Agent {
				launch = conversationModelOptions(conversation)
			}
		}
		launch = s.resolveDefaultModel(*task.Agent, launch)
		permission, err := s.scheduledPermission(ctx, *task.Agent, mode, launch.Model, launch.ModelProvider, nil)
		if err != nil {
			return nil, err
		}
		fields := map[string]json.RawMessage{"permissionMode": encodeJSON(permission), "allowBypass": encodeJSON(mode == "bypass")}
		task, err = s.performTaskOperationWithMode(ctx, task.ID, "tasks.start", fields, true)
		return task.ConversationID, err
	}
	conversation, err := s.db.Conversation(ctx, target.ConversationID)
	if err != nil {
		return nil, err
	}
	if err := checkConversationSchedule(conversation); err != nil {
		return nil, err
	}
	if received, _, err := s.scheduledDelivery(ctx, run); received || err != nil {
		return &conversation.ID, err
	}
	err = s.fireScheduledConversation(ctx, conversation, target, mode, "schedule:"+run.ID)
	return &conversation.ID, err
}

func (s *Server) scheduledPermission(ctx context.Context, agent, mode string, model, provider *string, stage *chatSession) (string, error) {
	if mode == "bypass" && supportsChatMode(agent, "bypass") {
		return "bypass", nil
	}
	if mode != "bypass" {
		switch agent {
		case "kimi", "codebuddy":
			return "auto", nil
		case "claude", "zcode":
			if stage != nil {
				stage.mu.Lock()
				var modes []string
				_ = json.Unmarshal(encodeJSON(stage.chat.items["state"]["permissionModes"]), &modes)
				stage.mu.Unlock()
				for _, candidate := range modes {
					if candidate == "auto" {
						return "auto", nil
					}
				}
			}
			fields := map[string]string{"agent": agent}
			if provider != nil {
				fields["modelProvider"] = *provider
			}
			catalog, _ := s.chatCatalogCall(ctx, encodeJSON(fields))
			if catalog != nil {
				for _, offered := range catalog.Models {
					if offered.AutoMode && (model == nil && offered.IsDefault || model != nil && offered.ID == *model) {
						return "auto", nil
					}
				}
			}
		}
		if supportsChatMode(agent, "acceptEdits") {
			return "acceptEdits", nil
		}
	}
	return "", protocol.Reject("chat-option-invalid", agent+" has no mode this unattended run can work in")
}

func (s *Server) waitingSchedulePlan(conversation store.Conversation) string {
	if conversation.SessionID != nil {
		if value, ok := s.chatSessions.Load(*conversation.SessionID); ok {
			stage := value.(*chatSession)
			stage.mu.Lock()
			defer stage.mu.Unlock()
			ids := stage.chat.pendingIDs(true)
			if len(ids) > 0 {
				return ids[len(ids)-1]
			}
		}
	}
	return ""
}

func (s *Server) fireScheduledConversation(ctx context.Context, conversation store.Conversation, target scheduledTarget, mode, ref string) error {
	conn, err := s.readyDaemon(ctx)
	if err != nil {
		return err
	}
	conversation, err = s.db.Conversation(ctx, conversation.ID)
	if err != nil {
		return err
	}
	if err := checkConversationSchedule(conversation); err != nil {
		return err
	}
	var stage *chatSession
	if conversation.SessionID != nil {
		if value, found := s.chatSessions.Load(*conversation.SessionID); found {
			stage = value.(*chatSession)
		} else {
			return protocol.Reject("chat-not-running", "the conversation is awaiting daemon replay")
		}
	}
	if stage != nil && s.waitingSchedulePlan(conversation) == "" {
		updated, stopped, err := s.refreshLiveDefaultModel(ctx, conn, conversation, stage)
		if err != nil {
			return err
		}
		if stopped {
			conversation, stage = updated, nil
		}
	}
	if target.Kind == "resume" {
		pinned := conversation.ChatOptions.Account
		kept := pinned != nil && s.accountExists(conversation.Agent, *pinned)
		if stage != nil && !kept && !stage.usesModelProvider && stage.account != "" &&
			stageAccount(stage) != s.effectiveAccount(conversation.Agent, nil) {
			conversation, err = s.stopChatWithPolicy(ctx, conn, stage, stopIdleChat)
			if err != nil {
				return err
			}
			stage = nil
		}
		if stage == nil {
			if err := s.resumeScheduledConversation(ctx, conversation, nil); err != nil {
				return err
			}
		}
		return s.sendScheduledMessage(ctx, conn, conversation.ID, scheduledContinueText, ref, nil, nil, false)
	}
	var text string
	if target.Text != nil {
		text = *target.Text
	}
	references, err := normalizeChatReferences(text, target.References)
	if err != nil {
		return err
	}
	model := s.modelOptionsForConversation(conversation)
	permission, err := s.scheduledPermission(ctx, conversation.Agent, mode, model.Model, model.ModelProvider, stage)
	if err != nil {
		return err
	}
	plan := s.waitingSchedulePlan(conversation)
	if target.Plan != "" && plan != target.Plan {
		return protocol.Reject("plan-answered", "the scheduled plan is no longer waiting")
	}
	if plan != "" && len(target.Resumes) == 0 {
		decision := conversationInput{ID: conversation.ID, RequestID: plan, Decision: "allowForSession", Mode: permission, scheduledRef: ref}
		if text != "" || len(target.Images) > 0 {
			decision.scheduledRef = ref + ":plan"
		}
		// DSH approves a plan into its live editing policy. Only advertise bypass
		// when it can be selected after the approval has left planning mode.
		if conversation.Agent == "dsh" && permission == "bypass" {
			decision.Mode = "acceptEdits"
		}
		if _, err := s.conversationCallWithInput(ctx, nil, "conversations.respond", nil, decision); err != nil {
			return err
		}
		if decision.Mode != permission || usesACP(conversation.Agent) && conversation.Agent != "dsh" {
			if err := s.setConversationOption(ctx, conn, conversation, "permissionMode", permission); err != nil {
				return err
			}
		}
		if text == "" && len(target.Images) == 0 {
			return nil
		}
	} else {
		if stage != nil {
			stage.mu.Lock()
			currentMode := stage.chat.permission
			stage.mu.Unlock()
			if currentMode != permission {
				err := s.setConversationOption(ctx, conn, conversation, "permissionMode", permission)
				if err != nil && !conversation.PlanOnly {
					stopped, err := s.stopChatWithPolicy(ctx, conn, stage, stopIdleChat)
					if err != nil {
						return protocol.Reject("chat-busy", "the chat cannot switch its unattended mode while the agent works")
					}
					conversation, stage = stopped, nil
				}
			}
		}
		if stage == nil {
			patch := map[string]any{"permissionMode": permission, "allowBypass": mode == "bypass"}
			if err := s.db.PatchConversationChatOptions(ctx, conversation.ID, nil, encodeJSON(patch)); err != nil {
				return err
			}
			if err := s.resumeScheduledConversation(ctx, conversation, new(mode == "bypass")); err != nil {
				return err
			}
		}
	}
	if text == "" && len(target.Images) == 0 {
		text = "按上面定下的计划开始实现。"
		if len(target.Resumes) != 0 {
			text = scheduledContinueText
		}
	}
	message := strings.TrimSpace(scheduledUnattendedNote + "\n\n" + text)
	return s.sendScheduledMessage(ctx, conn, conversation.ID, message, ref, target.Images,
		encodeChatReferences(references, textLength(scheduledUnattendedNote)+2), true)
}

func (s *Server) resumeScheduledConversation(ctx context.Context, conversation store.Conversation, allowBypass *bool) error {
	if conversation.TaskID == nil {
		_, err := s.startFreeChat(ctx, conversation.ID, allowBypass)
		return err
	}
	var fields map[string]json.RawMessage
	if allowBypass != nil {
		fields = map[string]json.RawMessage{"allowBypass": encodeJSON(*allowBypass)}
	}
	_, err := s.performTaskOperation(ctx, *conversation.TaskID, "tasks.resumeChat", fields)
	return err
}

func (s *Server) sendScheduledMessage(ctx context.Context, conn *daemon.Client, id, text, ref string,
	images []string, references []json.RawMessage, queue bool) error {
	conversation, err := s.db.Conversation(ctx, id)
	if err != nil {
		return err
	}
	if conversation.SessionID == nil {
		return protocol.Reject("chat-not-running", "chat-not-running")
	}
	value, found := s.chatSessions.Load(*conversation.SessionID)
	if !found {
		return protocol.Reject("chat-not-running", "chat-not-running")
	}
	stage := value.(*chatSession)
	stage.mu.Lock()
	err = s.sendChatMessage(ctx, conn, stage, conversation, conversationInput{Text: text, Ref: ref, Queue: queue, Images: images, References: references})
	stage.mu.Unlock()
	if err == nil {
		s.broadcastConversation(ctx, id)
	}
	return err
}

func (s *Server) scheduledDelivery(ctx context.Context, run store.ScheduledRun) (bool, *string, error) {
	target := scheduleTarget(run)
	if target.Kind == "task" {
		task, err := s.db.Task(ctx, target.TaskID)
		if rejectionReason(err) == "task-not-found" {
			return false, nil, nil
		}
		return err == nil && task.Status != protocol.Pending, task.ConversationID, err
	}
	id := target.ConversationID
	if target.Kind == "routine" {
		id = run.ID
	}
	if !scheduleUUID(id) {
		return false, nil, nil
	}
	stages, err := s.db.Stages(ctx, id)
	if err != nil {
		return false, nil, err
	}
	ref := "schedule:" + run.ID
	for _, stage := range stages {
		if stage.EndedAt != nil && *stage.EndedAt < run.CreatedAt {
			continue
		}
		var sent, queued bool
		err := visitChatLog(s.chatLog(id, stage.ID), func(record chatRecord) {
			if record.At < run.CreatedAt || record.Ref != ref && (target.Kind != "resume" || record.Ref != "usage-limit:"+run.ID) {
				return
			}
			switch record.Dir {
			case "out", "receipt":
				sent = true
			case "queue":
				queued = record.Text != nil
			}
		})
		if err != nil || sent || queued {
			return sent || queued, &id, err
		}
	}
	if target.Plan != "" && (target.Text == nil || *target.Text == "") && len(target.Images) == 0 {
		answered, err := s.scheduledPlanAnswered(ctx, run, target)
		return answered, &id, err
	}
	return false, nil, nil
}

func (s *Server) scheduledPlanAnswered(ctx context.Context, run store.ScheduledRun, target scheduledTarget) (bool, error) {
	stages, err := s.db.Stages(ctx, target.ConversationID)
	if err != nil {
		return false, err
	}
	for _, stage := range stages {
		if stage.EndedAt != nil && *stage.EndedAt < run.CreatedAt {
			continue
		}
		driver := newChatDriver(stage.Agent, stage.ID)
		if _, err := readChatLog(s.chatLog(target.ConversationID, stage.ID), driver); err != nil {
			return false, err
		}
		if item := driver.items["a:"+target.Plan]; item != nil && item["resolution"] != nil {
			return true, nil
		}
	}
	return false, nil
}
