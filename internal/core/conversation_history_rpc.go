package core

import (
	"context"
	"encoding/json"
	"strings"

	"helico/internal/protocol"
)

func (s *Server) conversationHistoryCall(ctx context.Context, c *client, method string, raw json.RawMessage) (any, error) {
	if method == "conversations.messages" {
		input, err := parseConversationQuery(raw, false)
		if err != nil {
			return nil, err
		}
		conversation, err := s.db.Conversation(ctx, input.ID)
		if err != nil {
			return nil, err
		}
		if c != nil && c.gateway && string(conversation.Channel) != "null" {
			return nil, protocol.Reject("conversation-not-found", "no conversation "+input.ID)
		}
		return s.db.ChatHistory(ctx, input.ID)
	}
	fields, err := object(raw)
	if err != nil {
		return nil, invalid("expected an object")
	}
	var query string
	var includeTasks *bool
	if json.Unmarshal(fields["query"], &query) != nil {
		return nil, invalid("query must contain 1–200 characters")
	}
	query = strings.TrimSpace(query)
	if query == "" || textLength(query) > 200 {
		return nil, invalid("query must contain 1–200 characters")
	}
	if value, ok := fields["includeTasks"]; ok {
		if json.Unmarshal(value, &includeTasks) != nil || includeTasks == nil {
			return nil, invalid("includeTasks must be a boolean")
		}
	}
	return s.db.SearchConversations(ctx, query, includeTasks != nil && *includeTasks)
}
