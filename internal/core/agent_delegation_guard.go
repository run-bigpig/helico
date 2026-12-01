package core

import (
	"context"
	"path/filepath"
	"slices"

	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) agentCallCapacity(ctx context.Context, agent, excluding string) (bool, error) {
	settings, _, err := loadChatSettings(filepath.Join(s.dataHome, "chat-settings.json"))
	if err != nil {
		return false, err
	}
	sessions, err := s.db.SessionConversations(ctx)
	if err != nil {
		return false, err
	}
	active := make(map[string]string, len(sessions))
	for _, c := range sessions {
		active[c.ID] = c.Agent
	}
	s.chatLaunching.Range(func(key, _ any) bool {
		id := key.(string)
		if _, found := active[id]; !found {
			if c, err := s.db.Conversation(ctx, id); err == nil {
				active[id] = c.Agent
			}
		}
		return ctx.Err() == nil
	})
	delete(active, excluding)
	var sameAgent int
	for _, kind := range active {
		if kind == agent {
			sameAgent++
		}
	}
	perAgent := settings.AgentConcurrency[agent]
	if perAgent == 0 {
		perAgent = 6
	}
	return len(active) < settings.MaxConcurrentAgents && sameAgent < perAgent, ctx.Err()
}

func delegationRootsOverlap(left, right []string) bool {
	return slices.ContainsFunc(left, func(a string) bool {
		a = worktreePathKey(a)
		return slices.ContainsFunc(right, func(b string) bool {
			b = worktreePathKey(b)
			return worktreePathContains(a, b) || worktreePathContains(b, a)
		})
	})
}

func (s *Server) delegationWriterInRoots(ctx context.Context, conversation store.Conversation, excludeCall string) (bool, error) {
	rows, err := s.db.PendingAgentCalls(ctx, false)
	if err != nil {
		return false, err
	}
	roots := delegationRoots(conversation)
	for _, data := range rows {
		call, err := decodeAgentCall(data)
		if err != nil {
			return false, err
		}
		if call.ReadOnly || call.State == "queued" || call.ID == excludeCall {
			continue
		}
		var writing []string
		if call.Worktree != nil {
			writing = []string{call.Worktree.Dir}
		} else if call.Workspace == "shared" {
			parent, err := s.lookupDelegationChat(ctx, call.ParentID)
			if err != nil {
				return false, err
			}
			if parent.ID != "" {
				writing = delegationRoots(parent)
			}
		}
		if delegationRootsOverlap(roots, writing) {
			return true, nil
		}
	}
	return false, nil
}

func (s *Server) agentCallWriterBusy(ctx context.Context, parent store.Conversation, id string) (bool, error) {
	if blocked, err := s.delegationWriterInRoots(ctx, parent, id); blocked || err != nil {
		return blocked, err
	}
	conversations, err := s.db.SessionConversations(ctx)
	if err != nil {
		return false, err
	}
	for _, c := range conversations {
		if c.ID != parent.ID && !agentCallCallerReadOnly(c) && delegationRootsOverlap(delegationRoots(c), delegationRoots(parent)) &&
			delegationChatBusy(s.conversationView(c)) {
			return true, nil
		}
	}
	return false, nil
}

func (s *Server) guardAgentCallConversation(ctx context.Context, conversation store.Conversation, method string) error {
	if conversation.ParentConversationID != nil {
		switch method {
		case "conversations.send", "conversations.retryTurn", "conversations.setOption", "conversations.setAccount", "conversations.sendQueued",
			"conversations.cancelQueued", "conversations.interrupt", "conversations.stop", "conversations.stopBackground",
			"conversations.handoff", "conversations.setAdditionalProjects":
			return protocol.Reject("agent-call-managed", "请在主会话管理委派")
		case "conversations.respond":
			call, err := s.ownedAgentCall(ctx, *conversation.ParentConversationID, derefText(conversation.AgentCallID))
			if err != nil {
				return err
			}
			if !call.open() {
				return protocol.Reject("agent-call-managed", "委派已经结束")
			}
		}
		return nil
	}
	switch method {
	case "conversations.continue", "conversations.send", "conversations.retryTurn", "conversations.sendQueued", "conversations.setAdditionalProjects", "conversations.setAccount":
		writing, err := s.delegationWriterInRoots(ctx, conversation, "")
		if err != nil {
			return err
		}
		if writing {
			return protocol.Reject("agent-call-writing", "委派的开发工作完成后才能继续当前会话")
		}
	}
	return nil
}
