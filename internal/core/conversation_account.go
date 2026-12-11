package core

import (
	"context"
	"encoding/json"
	"time"

	"helico/internal/agents/accounts"
	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) requireConversationAccount(agent, account string, provider *string) error {
	if provider != nil {
		return protocol.Reject("account-on-provider", "使用模型服务商的会话不用 Agent 账号")
	}
	if !s.accountExists(agent, account) {
		return protocol.Reject("account-unknown", "没有这个账号")
	}
	return nil
}

func (s *Server) setConversationModel(ctx context.Context, raw json.RawMessage) (store.Conversation, error) {
	fields, err := object(raw)
	var input struct {
		ID      string
		Binding *accounts.ModelBinding
		Account *string
	}
	if err != nil || len(fields["binding"]) == 0 || json.Unmarshal(raw, &input) != nil || !scheduleUUID(input.ID) {
		return store.Conversation{}, invalid("invalid conversation model binding")
	}
	if fields["account"] != nil && (input.Account == nil || !agentAccountID.MatchString(*input.Account) || input.Binding == nil) {
		return store.Conversation{}, invalid("invalid account for this model binding")
	}
	s.agentDelegation.mu.Lock()
	defer s.agentDelegation.mu.Unlock()
	release, err := s.lockConversationLaunches([]string{input.ID})
	if err != nil {
		return store.Conversation{}, err
	}
	defer release()
	conversation, err := s.db.Conversation(ctx, input.ID)
	if err != nil {
		return conversation, err
	}
	if err := s.guardAgentCallConversation(ctx, conversation, "conversations.setModel"); err != nil {
		return conversation, err
	}
	switch {
	case conversation.ArchivedAt != nil:
		return conversation, protocol.Reject("conversation-archived", "take the conversation out of the archive first")
	case s.investigationPreparation(conversation) != nil:
		return conversation, protocol.Reject("conversation-preparing", "the issue is still being fetched")
	case string(conversation.Channel) != "null", string(conversation.Profile) != "null", conversation.WorkspaceReadOnly,
		conversation.SquadRunID != nil, conversation.HelperOf != nil, conversation.DiscussionID != nil:
		return conversation, protocol.Reject("conversation-auth-managed", "此会话的模型由运行配置指定")
	}
	if conversation.TaskID != nil {
		task, taskDone, err := s.beginTaskOperation(ctx, *conversation.TaskID, "run-in-progress")
		if err != nil {
			return conversation, err
		}
		defer taskDone()
		if task.SquadID != nil || !sameText(task.ConversationID, &conversation.ID) || task.Status == protocol.Abandoned {
			return conversation, protocol.Reject("conversation-auth-managed", "此任务当前无法更换模型")
		}
	}
	var provider, model, effort *string
	if input.Binding != nil {
		if input.Account != nil {
			if err := s.requireConversationAccount(conversation.Agent, *input.Account, input.Binding.ModelProvider); err != nil {
				return conversation, err
			}
		}
		if err := s.validateModelBinding(ctx, conversation.Agent, *input.Binding, input.Account); err != nil {
			return conversation, err
		}
		provider, model, effort = input.Binding.ModelProvider, &input.Binding.Model, input.Binding.Effort
	}
	if sameText(conversation.ModelProvider, provider) && sameText(conversation.ChatOptions.Account, input.Account) &&
		sameText(conversation.ChatOptions.Model, model) && sameText(conversation.ChatOptions.Effort, effort) {
		return s.conversationView(conversation), nil
	}
	changedAt := time.Now().UnixMilli()
	s.beginLimitUserAction(input.ID)
	defer s.endLimitUserAction(input.ID)
	if conversation.SessionID != nil {
		conn, err := s.readyDaemon(ctx)
		if err != nil {
			return conversation, err
		}
		conversation, err = s.db.Conversation(ctx, input.ID)
		if err != nil {
			return conversation, err
		}
		if err := s.stopForHandoff(ctx, conn, conversation, stopIdleChat, "chat-busy"); err != nil {
			return conversation, err
		}
	}
	if conversation.AutoInvestigationID != nil {
		if err := s.automatic.TakeOver(ctx, input.ID); err != nil {
			return conversation, err
		}
	}
	if err := s.db.SetConversationModel(ctx, conversation, provider, model, effort, input.Account); err != nil {
		return conversation, err
	}
	s.releaseScheduledConversation(ctx, input.ID, changedAt)
	s.broadcastConversation(ctx, input.ID)
	conversation, err = s.db.Conversation(ctx, input.ID)
	return s.conversationView(conversation), err
}
