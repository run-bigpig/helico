package core

import (
	"context"
	"slices"

	"helico/internal/store"
)

func (s *Server) recoverDiscussions(ctx context.Context) error {
	ids, err := s.db.ActiveDiscussionIDs(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.forDiscussion(id, func() error { return s.reconcileDiscussion(ctx, id) }); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) reconcileDiscussion(ctx context.Context, id string) error {
	discussions, err := s.db.Discussions(ctx, id)
	if err != nil {
		return err
	}
	d := discussions[0]
	posts, err := s.db.DiscussionPosts(ctx, id)
	if err != nil {
		return err
	}
	for _, post := range posts {
		if post.State != "pending" || post.MemberID == nil {
			continue
		}
		memberIndex := slices.IndexFunc(d.Members, func(member store.DiscussionMember) bool { return member.ID == *post.MemberID })
		if memberIndex < 0 {
			continue
		}
		member := d.Members[memberIndex]
		if err := s.recoverDiscussionPost(ctx, member.ConversationID, post.ID); err != nil {
			return err
		}
	}
	if _, err := s.announceDiscussion(ctx, id); err != nil {
		return err
	}
	return s.advanceDiscussion(ctx, id)
}

func (s *Server) recoverDiscussionPost(ctx context.Context, conversationID, postID string) error {
	conversation, err := s.db.Conversation(ctx, conversationID)
	if err != nil {
		return err
	}
	ref := discussionRefPrefix + postID
	if conversation.SessionID != nil {
		if _, err := s.readyDaemon(ctx); err != nil {
			return err
		}
		if session, found := s.chatSessions.Load(*conversation.SessionID); found {
			stage := session.(*chatSession)
			stage.mu.Lock()
			running := stage.chat.turnRef == ref || slices.ContainsFunc(stage.chat.queue, func(queued chatQueued) bool { return queued.Ref == ref })
			stage.mu.Unlock()
			if running {
				return nil
			}
		}
	}
	stages, err := s.db.Stages(ctx, conversation.ID)
	if err != nil {
		return err
	}
	for _, stage := range slices.Backward(stages) {
		items, err := s.stageChatItems(ctx, stage)
		if err != nil {
			return err
		}
		for _, item := range items {
			if item["kind"] != "turn" || item["id"] != "turn:"+ref {
				continue
			}
			failure := chatStateText(item["error"])
			if state, _ := item["state"].(string); state != "completed" && failure == nil {
				failure = &state
			}
			_, err = s.settleDiscussionPost(ctx, postID, conversation.ID, discussionTurnReply(items, postID), failure)
			return err
		}
	}
	_, err = s.settleDiscussionPost(ctx, postID, conversation.ID, "", new("agent-lost"))
	return err
}
