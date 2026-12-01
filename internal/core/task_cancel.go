package core

import (
	"context"
	"encoding/json"
	"path/filepath"

	"helico/internal/protocol"
)

func (s *Server) cancelTask(ctx context.Context, task protocol.Task, raw json.RawMessage) (protocol.Task, error) {
	reason, err := optionalTaskReason(raw)
	if err != nil {
		return task, err
	}
	switch task.Status {
	case protocol.Done:
		return task, protocol.Reject("task-done", "task-done")
	case protocol.Abandoned:
		return task, protocol.Reject("task-cancelled", "task-cancelled")
	}
	if task.SquadID != nil {
		if err := s.cancelSquadTask(ctx, task.ID); err != nil {
			return task, err
		}
	}
	s.agentDelegation.mu.Lock()
	defer s.agentDelegation.mu.Unlock()
	if err := s.stopTaskConversation(ctx, task); err != nil {
		return task, err
	}
	if task.ConversationID != nil {
		if err := s.cancelAgentCallsForParent(ctx, *task.ConversationID); err != nil {
			return task, err
		}
	}
	removePlanningCheckouts(ctx, filepath.Join(s.dataHome, "worktrees"), task.ID)
	saved, err := s.db.SaveTask(ctx, task.ID, false, func(current *protocol.Task, _ func(string) (protocol.Task, error)) error {
		current.Status, current.AbandonReason = protocol.Abandoned, reason
		current.AwaitingInput, current.AutoRun = false, false
		return nil
	})
	if err == nil {
		s.taskChanged(saved)
	}
	return saved, err
}

func (s *Server) stopTaskConversation(ctx context.Context, task protocol.Task) error {
	if task.ConversationID == nil {
		return nil
	}
	return s.stopConversationSession(ctx, *task.ConversationID, stopAnyChat)
}

func (s *Server) stopConversationSession(ctx context.Context, id string, policy chatStopPolicy) error {
	conversation, err := s.db.Conversation(ctx, id)
	if err != nil || conversation.SessionID == nil {
		return err
	}
	conn, err := s.readyDaemon(ctx)
	if err != nil {
		return err
	}
	conversation, err = s.db.Conversation(ctx, conversation.ID)
	if err != nil || conversation.SessionID == nil {
		return err
	}
	value, active := s.chatSessions.Load(*conversation.SessionID)
	if !active {
		return protocol.Reject("chat-not-running", "chat-not-running")
	}
	_, err = s.stopChatWithPolicy(ctx, conn, value.(*chatSession), policy)
	return err
}

func (s *Server) reopenTask(ctx context.Context, task protocol.Task) (protocol.Task, error) {
	if task.Status != protocol.Abandoned {
		return task, protocol.Reject("not-cancelled", "not-cancelled")
	}
	redone, err := s.db.TaskRedone(ctx, task.ID)
	if err != nil {
		return task, err
	}
	if redone {
		return task, protocol.Reject("task-redone", "task-redone")
	}
	saved, err := s.db.SaveTask(ctx, task.ID, false, func(current *protocol.Task, _ func(string) (protocol.Task, error)) error {
		current.Status, current.AbandonReason = protocol.Pending, nil
		for _, repo := range current.Repos {
			if repo.WorktreePath != nil {
				current.Status = protocol.Review
				break
			}
		}
		return nil
	})
	if err == nil {
		s.taskChanged(saved)
	}
	return saved, err
}
