package core

import (
	"context"
	"encoding/json"

	"helico/internal/store"
)

func (s *Server) discussionHistoryCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "discussions.list" {
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
		discussions, err := s.db.Discussions(ctx, "")
		if err != nil {
			return nil, err
		}
		for index := range discussions {
			discussions[index] = s.discussionView(ctx, discussions[index])
		}
		return discussions, nil
	}
	var issues taskParamIssues
	fields := issues.params(raw)
	if err := issues.err(); err != nil {
		return nil, err
	}
	id := issues.format(fields["id"], []any{"id"}, taskParamUUID, "uuid")
	if err := issues.err(); err != nil {
		return nil, err
	}
	if method == "discussions.posts" {
		return s.db.DiscussionPosts(ctx, id)
	}
	discussions, err := s.db.Discussions(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.discussionView(ctx, discussions[0]), nil
}

func (s *Server) discussionView(ctx context.Context, discussion store.Discussion) store.Discussion {
	for index, member := range discussion.Members {
		if member.Status == "working" {
			if conversation, err := s.db.Conversation(ctx, member.ConversationID); err == nil {
				view := s.conversationView(conversation)
				if view.Chat != nil && view.Chat.Turn == "awaiting" {
					discussion.Members[index].Status = "awaiting"
				}
			}
		}
	}
	return discussion
}
