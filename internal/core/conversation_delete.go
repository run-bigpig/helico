package core

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"

	"github.com/google/uuid"

	"helico/internal/protocol"
	"helico/internal/sources"
	"helico/internal/store"
)

func (s *Server) deleteFreeConversation(ctx context.Context, conversation store.Conversation) error {
	switch {
	case conversation.ParentConversationID != nil:
		return protocol.Reject("agent-call-managed", "请在主会话管理委派")
	case conversation.SquadRunID != nil:
		return protocol.Reject("squad-managed", "squad-managed")
	case conversation.TaskID != nil:
		return protocol.Reject("task-conversation", "this conversation runs a task; go on from the task")
	}
	ids, err := s.db.ConversationTree(ctx, conversation.ID)
	if err != nil {
		return err
	}
	release, err := s.prepareConversationRemoval(ctx, ids)
	if err != nil {
		return err
	}
	defer release()
	if err := s.cancelAgentCallsForParent(ctx, conversation.ID); err != nil {
		return err
	}
	if err := s.db.DeleteFreeConversation(ctx, conversation.ID, ids); err != nil {
		return err
	}
	for _, id := range ids {
		s.conversationDeleted(id)
	}
	s.cleanRemovedConversations(ids, conversation.Source, nil)
	if conversation.AutoInvestigationID != nil {
		s.automatic.Changed()
	}
	return nil
}

func (s *Server) prepareConversationRemoval(ctx context.Context, ids []string) (func(), error) {
	release, err := s.lockConversationLaunches(ids)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if err := s.stopConversationSession(ctx, id, stopAnyChat); err != nil {
			release()
			return nil, err
		}
	}
	return release, nil
}

func (s *Server) lockConversationLaunches(ids []string) (func(), error) {
	var locked []string
	release := func() {
		for _, id := range locked {
			s.chatLaunching.Delete(id)
		}
	}
	for _, id := range ids {
		if _, launching := s.chatLaunching.LoadOrStore(id, struct{}{}); launching {
			release()
			return nil, protocol.Reject("conversation-running", "conversation-running")
		}
		locked = append(locked, id)
	}
	return release, nil
}

func (s *Server) cleanRemovedConversations(ids []string, sourceData json.RawMessage, freed map[string]struct{}) {
	if err := s.interruptRemovedHelperJobs(s.ctx, ids); err != nil && s.ctx.Err() == nil {
		log.Printf("Close removed helper jobs: %v", err)
	}
	s.sourceUpdates.ConversationChanged()
	var source protocol.TaskSource
	if json.Unmarshal(sourceData, &source) == nil && source.Provider != "" {
		s.sources.NotifyInbox(sources.Ref{Provider: source.Provider, Instance: source.Instance})
	}
	if freed == nil {
		freed = make(map[string]struct{})
	}
	for _, id := range ids {
		s.investigations.Delete(id)
		s.closeBrowserForConversation(s.ctx, id)
		if err := s.attachments.VisitConversationMentions(s.ctx, id, func(image string) { freed[image] = struct{}{} }); err != nil && s.ctx.Err() == nil {
			log.Printf("Find attachments from removed conversation %s: %v", id, err)
		}
		if err := s.removeConversationFiles(id); err != nil {
			log.Printf("remove conversation %s files: %v", id, err)
		}
	}
	if len(freed) != 0 {
		go func() {
			if _, err := s.attachments.Sweep(s.ctx, s.db, freed); err != nil && s.ctx.Err() == nil {
				log.Printf("Free attachments after deletion: %v", err)
			}
		}()
	}
}

func (s *Server) removeConversationFiles(id string) error {
	if len(id) != 36 || uuid.Validate(id) != nil {
		return errors.New("invalid conversation ID")
	}
	var result error
	sessions, err := os.OpenRoot(filepath.Join(s.dataHome, "sessions"))
	if err == nil {
		defer sessions.Close()
		if info, err := sessions.Lstat(id); err == nil && info.IsDir() {
			for _, folder := range []string{"handoffs", "stages", "launch"} {
				result = errors.Join(result, sessions.RemoveAll(filepath.Join(id, folder)))
			}
			s.wire.mu.Lock()
			result = errors.Join(result, sessions.RemoveAll(filepath.Join(id, "wire")))
			s.forgetWireCaps(id + "/wire")
			s.wire.mu.Unlock()
			if err := sessions.Remove(filepath.Join(id, "investigation.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
				result = errors.Join(result, err)
			}
			_ = sessions.Remove(id)
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			result = err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		result = err
	}
	attachments, err := os.OpenRoot(filepath.Join(s.dataHome, "attachments"))
	if err == nil {
		defer attachments.Close()
		result = errors.Join(result, attachments.RemoveAll(filepath.Join("pasted", id)))
	} else if !errors.Is(err, os.ErrNotExist) {
		result = errors.Join(result, err)
	}
	return result
}
