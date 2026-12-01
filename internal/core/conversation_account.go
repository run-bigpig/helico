package core

import (
	"context"
	"encoding/json"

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

func (s *Server) setConversationAccount(ctx context.Context, raw json.RawMessage) (store.Conversation, error) {
	fields, err := object(raw)
	var input struct {
		ID      string
		Account *string
	}
	if err != nil || json.Unmarshal(raw, &input) != nil || !scheduleUUID(input.ID) ||
		len(fields["account"]) == 0 || input.Account != nil && !agentAccountID.MatchString(*input.Account) {
		return store.Conversation{}, invalid("invalid conversation or account")
	}
	if _, launching := s.chatLaunching.LoadOrStore(input.ID, struct{}{}); launching {
		return store.Conversation{}, protocol.Reject("conversation-running", "conversation-running")
	}
	defer s.chatLaunching.Delete(input.ID)
	conversation, err := s.db.Conversation(ctx, input.ID)
	if err != nil {
		return conversation, err
	}
	if err := s.guardAgentCallConversation(ctx, conversation, "conversations.setAccount"); err != nil {
		return conversation, err
	}
	switch {
	case string(conversation.Channel) != "null":
		return conversation, protocol.Reject("channel-managed", "this conversation answers a chat platform")
	case conversation.SquadRunID != nil || conversation.ParentConversationID != nil:
		return conversation, protocol.Reject("squad-managed", "本次运行沿用团队配置")
	}
	if input.Account != nil {
		if err := s.requireConversationAccount(conversation.Agent, *input.Account, conversation.ModelProvider); err != nil {
			return conversation, err
		}
	}
	if sameText(input.Account, conversation.ChatOptions.Account) {
		return s.conversationView(conversation), nil
	}
	restart := false
	if conversation.SessionID != nil {
		conn, err := s.readyDaemon(ctx)
		if err != nil {
			return conversation, err
		}
		conversation, err = s.db.Conversation(ctx, input.ID)
		if err != nil {
			return conversation, err
		}
		if conversation.SessionID != nil {
			value, found := s.chatSessions.Load(*conversation.SessionID)
			if !found {
				return conversation, protocol.Reject("chat-not-running", "the conversation is awaiting daemon replay")
			}
			stage := value.(*chatSession)
			selected := s.effectiveAccount(conversation.Agent, input.Account)
			stage.mu.Lock()
			busy := stage.activity() != "idle" || len(stage.chat.queue) != 0
			change := !stage.usesModelProvider && stageAccount(stage) != selected
			stage.mu.Unlock()
			if busy {
				return conversation, protocol.Reject("chat-busy", "请在回合结束后切换账号")
			}
			if change {
				conversation, err = s.stopChatWithPolicy(ctx, conn, stage, stopIdleChat)
				if err != nil {
					return conversation, err
				}
				restart = conversation.TaskID == nil
			}
		}
	}
	patch := map[string]any{conversation.Agent: map[string]*string{"account": input.Account}}
	if err := s.db.PatchConversationChatOptions(ctx, input.ID, conversation.SessionID, encodeJSON(patch)); err != nil {
		return conversation, err
	}
	if restart {
		return s.launchFreeChat(ctx, input.ID, nil)
	}
	s.broadcastConversation(ctx, input.ID)
	conversation, err = s.db.Conversation(ctx, input.ID)
	return s.conversationView(conversation), err
}
