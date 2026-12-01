package core

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"

	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) createConversationHelper(ctx context.Context, input freeChatInput, origin conversationOrigin) (store.Conversation, error) {
	if input.Worktree || input.Branch != "" || input.ProfileID != "" || origin.ID != "" || origin.RoutineID != nil {
		return store.Conversation{}, invalid("这个会话不能创建小助手")
	}
	if input.PermissionMode == "plan" || !supportsChatMode(input.Agent, input.PermissionMode) {
		return store.Conversation{}, protocol.Reject("chat-option-invalid", "小助手不能使用这个权限模式")
	}
	if input.PermissionMode == "bypass" && !input.AllowBypass {
		input.PermissionMode = "acceptEdits"
		if input.Agent == "kimi" || input.Agent == "pi" {
			input.PermissionMode = "ask"
		}
	}
	s.worktreeWrites.Lock()
	parent, err := s.db.Conversation(ctx, input.HelperOf)
	if err != nil {
		s.worktreeWrites.Unlock()
		return store.Conversation{}, err
	}
	id, err := s.saveConversationHelper(ctx, input, parent)
	s.worktreeWrites.Unlock()
	if err != nil {
		return store.Conversation{}, err
	}
	s.broadcastConversation(ctx, id)
	if input.DeferStart {
		return s.db.Conversation(ctx, id)
	}
	return s.startFreeChat(ctx, id, &input.AllowBypass)
}

func (s *Server) saveConversationHelper(ctx context.Context, input freeChatInput, parent store.Conversation) (string, error) {
	stages, err := s.db.Stages(ctx, parent.ID)
	if err != nil {
		return "", err
	}
	modelProvider := parent.ModelProvider
	if len(stages) != 0 {
		modelProvider = nil
		var route *modelProviderRoute
		if json.Unmarshal(stages[len(stages)-1].ProviderRoute, &route) == nil && route != nil {
			modelProvider = optionalText(route.ProviderID)
		}
	}
	provider, _, err := s.modelProviderForStage(ctx, modelProvider, "", input.Agent, false)
	if err != nil {
		return "", err
	}
	if provider != nil {
		if err := provider.validateOptions(input.Agent, input.Model, input.Effort); err != nil {
			return "", err
		}
	}
	var options map[string]json.RawMessage
	var agentOptions store.ConversationChatOptions
	_ = json.Unmarshal(parent.StoredChatOptions, &options)
	_ = json.Unmarshal(options[input.Agent], &agentOptions)
	input.Account = agentOptions.Account
	var projects []string
	if err := json.Unmarshal(parent.ProjectPaths, &projects); err != nil {
		return "", err
	}
	var starts map[string]string
	if err := json.Unmarshal(parent.ProjectStarts, &starts); err != nil {
		return "", err
	}
	id := uuid.NewString()
	err = s.db.CreateConversation(ctx, store.ChatLaunch{ConversationID: id, Agent: input.Agent, Title: "小助手", TitleLocked: true,
		CWD: parent.WorkspacePath, Projects: projects, ModelProvider: modelProvider, HelperOf: &parent.ID,
		ChatOptions: storedChatOptions(input.Agent, nil, input.taskChatOptions, input.AllowBypass)}, starts, nil)
	return id, err
}
