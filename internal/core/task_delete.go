package core

import (
	"context"
	"encoding/json"
	"path/filepath"

	"github.com/google/uuid"

	"helico/internal/protocol"
)

func (s *Server) deleteTask(ctx context.Context, task protocol.Task) error {
	if task.SquadID != nil {
		if err := s.cancelSquadTask(ctx, task.ID); err != nil {
			return err
		}
	}
	s.agentDelegation.mu.Lock()
	defer s.agentDelegation.mu.Unlock()
	conversations, err := s.db.TaskConversations(ctx, task.ID)
	if err != nil {
		return err
	}
	release, err := s.prepareConversationRemoval(ctx, conversations)
	if err != nil {
		return err
	}
	defer release()
	for _, id := range conversations {
		if err := s.cancelAgentCallsForParent(ctx, id); err != nil {
			return err
		}
	}

	s.taskWrites.Lock()
	removed, err := s.db.DeleteTask(ctx, task.ID, conversations)
	if err == nil {
		for _, id := range conversations {
			s.conversationDeleted(id)
		}
		s.taskDeleted(task.ID)
		for _, dependent := range removed.Dependents {
			s.taskChanged(dependent)
		}
	}
	s.taskWrites.Unlock()
	if err != nil {
		return err
	}
	var images []protocol.TaskImage
	var snapshot protocol.SourceSnapshot
	_ = json.Unmarshal(removed.Images, &images)
	_ = json.Unmarshal(removed.SourceSnapshot, &snapshot)
	freed := make(map[string]struct{}, len(images)+len(snapshot.Images))
	for _, image := range append(images, snapshot.Images...) {
		freed[image.ID] = struct{}{}
	}
	s.cleanRemovedConversations(conversations, removed.Source, freed)
	// Worktrees may be the only copy of the agent's work. Git removes planning checkouts only if they are clean.
	if len(task.ID) == 36 && uuid.Validate(task.ID) == nil {
		removePlanningCheckouts(ctx, filepath.Join(s.dataHome, "worktrees"), task.ID)
	}
	return nil
}
