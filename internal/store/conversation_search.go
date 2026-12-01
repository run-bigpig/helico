package store

import (
	"context"
	"strings"
	"unicode/utf16"
)

type ConversationSearchHit struct {
	ConversationID string `json:"conversationId"`
	Snippet        string `json:"snippet"`
}

func (s *Store) SearchConversations(ctx context.Context, query string, includeTasks bool) ([]ConversationSearchHit, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.conversation_id, m.text, MAX(m.sequence)
		FROM conversation_messages m JOIN conversations c ON c.id = m.conversation_id
		WHERE instr(lower(m.text), lower(?)) > 0 AND (c.task_id IS NULL OR ?)
			AND c.discussion_id IS NULL AND c.squad_run_id IS NULL AND c.helper_of IS NULL
			AND c.parent_conversation_id IS NULL AND c.channel IS NULL
		GROUP BY m.conversation_id`, query, includeTasks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hits := []ConversationSearchHit{}
	for rows.Next() {
		var hit ConversationSearchHit
		var text string
		var sequence int64
		if err := rows.Scan(&hit.ConversationID, &text, &sequence); err != nil {
			return nil, err
		}
		hit.Snippet = conversationSnippet(text, query)
		hits = append(hits, hit)
	}
	return hits, rows.Err()
}

func conversationSnippet(text, query string) string {
	flat := strings.Join(strings.Fields(text), " ")
	needle := strings.Join(strings.Fields(query), " ")
	folded := strings.ToLower(flat)
	at := max(0, strings.Index(folded, strings.ToLower(needle)))
	offset := len(utf16.Encode([]rune(folded[:at])))
	units := utf16.Encode([]rune(flat))
	start := max(0, offset-20)
	end := min(len(units), offset+len(utf16.Encode([]rune(needle)))+60)
	result := string(utf16.Decode(units[start:end]))
	if start > 0 {
		result = "…" + result
	}
	if end < len(units) {
		result += "…"
	}
	return result
}
