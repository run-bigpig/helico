package core

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"

	"helico/internal/agents/jsonrpc"
	"helico/internal/daemon"
	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) setConversationOption(ctx context.Context, conn *daemon.Client, conversation store.Conversation, option, value string) error {
	if value == "" || textLength(value) > 200 || option != "permissionMode" && option != "model" && option != "effort" {
		return invalid("a valid option and a value of 1–200 characters are required")
	}
	if conversation.ParentConversationID != nil {
		return protocol.Reject("agent-call-managed", "请在主会话管理委派")
	}
	if conversation.SquadRunID != nil {
		return protocol.Reject("squad-managed", "本次运行沿用团队配置")
	}
	if conversation.WorkspaceReadOnly {
		if len(conversation.Profile) != 0 && string(conversation.Profile) != "null" {
			return protocol.Reject("profile-managed", "本次运行沿用智能体配置")
		}
		return protocol.Reject("squad-managed", "本次运行沿用团队配置")
	}
	if !supportedChatAgent(conversation.Agent) {
		return protocol.Reject("agent-unavailable", conversation.Agent+" chat options are unavailable")
	}
	if conversation.HelperOf != nil && option == "permissionMode" && value == "plan" {
		return protocol.Reject("chat-option-invalid", "小助手不能只做规划")
	}
	var err error
	if conversation.SessionID == nil {
		err = s.chooseStoppedChatOption(ctx, conversation, option, value)
	} else if active, found := s.chatSessions.Load(*conversation.SessionID); found {
		stage := active.(*chatSession)
		if stage.chat.claude != nil {
			err = s.chooseLiveClaudeOption(ctx, conn, stage, option, value)
		} else if stage.chat.acp != nil {
			err = s.chooseLiveACPOption(ctx, conn, stage, option, value)
		} else if stage.chat.zcode != nil {
			err = s.chooseLiveZCodeOption(ctx, conn, stage, option, value)
		} else if stage.chat.pi != nil {
			err = s.chooseLivePiOption(ctx, conn, stage, option, value)
		} else {
			stage.mu.Lock()
			err = s.chooseLiveCodexOption(ctx, stage, option, value)
			stage.mu.Unlock()
		}
	} else {
		return protocol.Reject("chat-not-running", "chat-not-running")
	}
	if err != nil {
		return err
	}
	if conversation.AutoInvestigationID != nil {
		if err := s.automatic.TakeOver(ctx, conversation.ID); err != nil {
			return err
		}
	}
	s.broadcastConversation(ctx, conversation.ID)
	return nil
}

func (s *Server) chooseLiveACPOption(parent context.Context, conn *daemon.Client, stage *chatSession, option, value string) error {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	stage.mu.Lock()
	err := validateLiveChatOption(stage, option, value)
	if err == nil && stage.activity() != "idle" {
		err = protocol.Reject("chat-busy", "请在回合结束后切换模式或模型")
	}
	if err == nil && stage.chat.agent == "dsh" && option == "permissionMode" {
		defer stage.mu.Unlock()
		if err := s.chooseLiveCodexOption(ctx, stage, option, value); err != nil {
			return err
		}
		return s.pumpChatQueue(ctx, conn, stage)
	}
	var frame jsonrpc.Frame
	var needed bool
	if err == nil {
		frame, needed, err = stage.chat.acpOption(option, value)
	}
	if needed {
		stage.optionChanging = true
	}
	stage.mu.Unlock()
	if err != nil {
		return err
	}
	if needed {
		_, err = s.callCodex(ctx, conn, stage, frame)
	}
	stage.mu.Lock()
	defer stage.mu.Unlock()
	stage.optionChanging = false
	if err != nil {
		return err
	}
	if _, required, err := stage.chat.acpOption(option, value); err != nil || required {
		return protocol.Reject("chat-option-invalid", stage.chat.agent+" 未确认配置变更")
	}
	if err := s.chooseLiveCodexOption(ctx, stage, option, value); err != nil {
		return err
	}
	return s.pumpChatQueue(ctx, conn, stage)
}

func validateLiveChatOption(stage *chatSession, option, value string) error {
	if stage.exited || stage.stopping {
		return protocol.Reject("chat-not-running", "chat-not-running")
	}
	state := stage.chat.items["state"]
	if stage.starting || !stage.chat.ready() || state == nil {
		return protocol.Reject("chat-starting", "the agent is still starting")
	}
	if option != "permissionMode" && stage.chat.turnRef != "" {
		return protocol.Reject("chat-busy", "the model and effort change between turns")
	}
	modelID := stage.chat.model
	if selected := chatStateText(state["model"]); selected != nil {
		modelID = *selected
	}
	return validateChatOption(state, modelID, option, value, false)
}

func (s *Server) chooseLiveClaudeOption(ctx context.Context, conn *daemon.Client, stage *chatSession, option, value string) error {
	var subtype string
	var fields map[string]any
	switch option {
	case "permissionMode":
		subtype, fields = "set_permission_mode", map[string]any{"mode": claudeModes[value]}
	case "model":
		subtype, fields = "set_model", map[string]any{"model": value}
	case "effort":
		subtype, fields = "apply_flag_settings", map[string]any{"settings": map[string]string{"effortLevel": value}}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return s.callClaude(ctx, conn, stage, "helico-option-"+uuid.NewString(), subtype, fields, func() error {
		return validateLiveChatOption(stage, option, value)
	})
}

func (s *Server) chooseLiveCodexOption(ctx context.Context, stage *chatSession, option, value string) error {
	if err := validateLiveChatOption(stage, option, value); err != nil {
		return err
	}
	return s.saveLiveChatOptions(ctx, stage, chatRecord{Dir: "option", At: time.Now().UnixMilli(), Option: option, Value: value})
}

func (s *Server) saveLiveChatOptions(ctx context.Context, stage *chatSession, records ...chatRecord) error {
	if err := appendChatRecords(stage.logPath, records); err != nil {
		return err
	}
	// The stage log is authoritative once appended. Recovery retries the SQLite projection.
	var items []chatItem
	for _, record := range records {
		items = append(items, stage.chat.apply(record)...)
	}
	stage.optionsPending = true
	err := s.persistChatOptions(ctx, stage)
	s.broadcastChatItems(stage.conversationID, items)
	return err
}

func (s *Server) persistChatOptions(ctx context.Context, stage *chatSession) error {
	patch := make(map[string]any)
	choices := make(map[string]string)
	for option, value := range stage.chat.optionChanges {
		if option == "permissionMode" {
			patch[option] = value
		} else {
			choices[option] = value
		}
	}
	if len(choices) > 0 {
		patch[stage.chat.agent] = choices
	}
	if err := s.db.PatchConversationChatOptions(ctx, stage.conversationID, &stage.sessionID, encodeJSON(patch)); err != nil {
		return err
	}
	stage.optionsPending = false
	return nil
}

func (s *Server) chooseStoppedChatOption(ctx context.Context, conversation store.Conversation, option, value string) error {
	if conversation.TaskID != nil {
		s.taskWrites.Lock()
		defer s.taskWrites.Unlock()
		if reason := s.taskOperations[*conversation.TaskID]; reason != "" {
			return protocol.Reject(reason, reason)
		}
	} else {
		if _, launching := s.chatLaunching.LoadOrStore(conversation.ID, struct{}{}); launching {
			return protocol.Reject("chat-starting", "the agent is still starting")
		}
		defer s.chatLaunching.Delete(conversation.ID)
	}
	current, err := s.db.Conversation(ctx, conversation.ID)
	if err != nil {
		return err
	}
	if current.SessionID != nil {
		return protocol.Reject("chat-starting", "the agent is still starting")
	}
	if current.AuthPending && option != "permissionMode" {
		return protocol.Reject("chat-option-invalid", "请在新认证方式启动后选择模型")
	}
	stages, err := s.db.Stages(ctx, current.ID)
	if err != nil {
		return err
	}
	var state chatItem
	if len(stages) > 0 && stages[len(stages)-1].Agent == current.Agent {
		items, err := s.stageChatItems(ctx, stages[len(stages)-1])
		if err != nil {
			return err
		}
		for _, item := range items {
			if item["kind"] == "state" {
				state = item
				break
			}
		}
	} else if len(stages) == 0 && current.HelperOf != nil {
		state = chatItem{"permissionModes": codexPermissionModes(false, false, false)}
		if option != "permissionMode" && current.ModelProvider == nil {
			if catalog := s.readCodexCatalog(ctx, nil); catalog != nil {
				state["models"] = catalog.Models
				for _, model := range catalog.Models {
					if model.IsDefault {
						state["model"] = model.ID
						break
					}
				}
			}
		}
	}
	if state == nil {
		return protocol.Reject("chat-option-invalid", "no chat stage of "+current.Agent+" to take options from")
	}
	model := current.ChatOptions.Model
	if model == nil {
		model = chatStateText(state["model"])
	}
	modelID := ""
	if model != nil {
		modelID = *model
	}
	if err := validateChatOption(state, modelID, option, value, !current.PlanOnly); err != nil {
		return err
	}
	patch := map[string]any{"permissionMode": value}
	if option != "permissionMode" {
		choice := map[string]any{option: value}
		if option == "model" && current.ChatOptions.Effort != nil {
			if err := validateChatOption(state, value, "effort", *current.ChatOptions.Effort, false); err != nil {
				choice["effort"] = nil
			}
		}
		patch = map[string]any{current.Agent: choice}
	}
	return s.db.PatchConversationChatOptions(ctx, current.ID, nil, encodeJSON(patch))
}

func validateChatOption(state chatItem, modelID, option, value string, bypassOnNextStart bool) error {
	if option == "permissionMode" {
		var modes []string
		_ = json.Unmarshal(encodeJSON(state["permissionModes"]), &modes)
		if slices.Contains(modes, value) || value == "bypass" && bypassOnNextStart {
			return nil
		}
		return protocol.Reject("chat-option-invalid", "this stage offers no permission mode "+value)
	}
	var models []chatModel
	_ = json.Unmarshal(encodeJSON(state["models"]), &models)
	if option == "model" {
		if slices.ContainsFunc(models, func(model chatModel) bool { return model.ID == value }) {
			return nil
		}
		return protocol.Reject("chat-option-invalid", "the agent lists no model "+value)
	}
	for _, model := range models {
		if model.ID == modelID && slices.Contains(model.Efforts, value) {
			return nil
		}
	}
	return protocol.Reject("chat-option-invalid", "the model takes no effort "+value)
}
