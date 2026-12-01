package store

import (
	"context"
	"database/sql"
)

type TitleRound struct {
	Sequence int64
	Number   int
	Messages []ChatMessage
}

func (s *Store) ClaimTitleRound(ctx context.Context, id string) (round TitleRound, err error) {
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		var previous int64
		if err := tx.QueryRowContext(ctx, "SELECT title_sequence,title_rounds FROM conversations WHERE id = ?", id).
			Scan(&previous, &round.Number); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT sequence,role,text,complete FROM conversation_messages
			WHERE conversation_id = ? AND sequence > ? AND role IN ('user','assistant') ORDER BY sequence`, id, previous)
		if err != nil {
			return err
		}
		defer rows.Close()
		var messages []ChatMessage
		var foundUser bool
		var lastAnswer int
		for rows.Next() {
			var message ChatMessage
			if err := rows.Scan(&message.Sequence, &message.Role, &message.Text, &message.Complete); err != nil {
				return err
			}
			messages = append(messages, message)
			if message.Role == "user" {
				foundUser = true
			} else if foundUser && message.Complete {
				lastAnswer = len(messages)
			}
		}
		if err := rows.Err(); err != nil || lastAnswer == 0 {
			return err
		}
		sequence := messages[lastAnswer-1].Sequence
		result, err := tx.ExecContext(ctx, `UPDATE conversations SET title_sequence = ?, title_rounds = title_rounds + 1
			WHERE id = ? AND title_sequence < ? AND title_locked = 0 AND archived_at IS NULL`, sequence, id, sequence)
		if err != nil {
			return err
		}
		if updated, err := result.RowsAffected(); err != nil || updated == 0 {
			return err
		}
		round.Sequence, round.Number = sequence, round.Number+1
		round.Messages = messages[max(0, lastAnswer-8):lastAnswer]
		return nil
	})
	return round, err
}

func (s *Store) SetGeneratedTitle(ctx context.Context, id, title string, sequence *int64) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE conversations SET title = ?
		WHERE id = ? AND title_locked = 0 AND archived_at IS NULL AND (? IS NULL OR title_sequence = ?)`,
		title, id, sequence, sequence)
	if err != nil {
		return false, err
	}
	updated, err := result.RowsAffected()
	return updated != 0, err
}
