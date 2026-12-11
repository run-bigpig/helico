package core

import (
	"context"
	"encoding/json"
	"strings"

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
	if discussion.Meeting != nil {
		for index := range discussion.Meeting.Materials {
			discussion.Meeting.Materials[index].Text = ""
		}
	}
	for index := range discussion.Members {
		member := &discussion.Members[index]
		if member.Status != "working" {
			continue
		}
		conversation, err := s.db.Conversation(ctx, member.ConversationID)
		if err != nil || conversation.SessionID == nil {
			continue
		}
		value, found := s.chatSessions.Load(*conversation.SessionID)
		if !found {
			continue
		}
		stage := value.(*chatSession)
		stage.mu.Lock()
		if !stage.exited {
			switch {
			case stage.activity() == "awaiting":
				member.Status = "awaiting"
			case stage.chat.codexReconnecting:
				member.ReconnectingPostID, _ = strings.CutPrefix(stage.chat.turnRef, discussionRefPrefix)
			}
		}
		stage.mu.Unlock()
	}
	return discussion
}
