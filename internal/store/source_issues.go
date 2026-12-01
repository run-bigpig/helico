package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"helico/internal/protocol"
)

type SourceIssueRelations struct {
	Imported      map[string]bool
	Dismissed     map[string]bool
	Conversations map[string]string
}

func (s *Store) SourceIssueRelations(ctx context.Context, provider, instance string) (SourceIssueRelations, error) {
	result := SourceIssueRelations{Imported: map[string]bool{}, Dismissed: map[string]bool{}, Conversations: map[string]string{}}
	rows, err := s.db.QueryContext(ctx, `
		SELECT 'imported', json_extract(source,'$.key'), NULL, 0 FROM tasks
		WHERE json_valid(source) AND json_extract(source,'$.provider') = ?1 AND json_extract(source,'$.instance') = ?2
		UNION ALL
		SELECT 'dismissed', key, NULL, 0 FROM dismissed_issues WHERE provider = ?1 AND instance = ?2
		UNION ALL
		SELECT 'conversation', json_extract(source,'$.key'), id, created_at FROM conversations
		WHERE json_valid(source) AND json_extract(source,'$.provider') = ?1 AND json_extract(source,'$.instance') = ?2
		ORDER BY 4 DESC`, provider, instance)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind string
		var key, id sql.NullString
		var time int64
		if err := rows.Scan(&kind, &key, &id, &time); err != nil {
			return result, err
		}
		if !key.Valid {
			continue
		}
		switch kind {
		case "imported":
			result.Imported[key.String] = true
		case "dismissed":
			result.Dismissed[key.String] = true
		case "conversation":
			if id.Valid && result.Conversations[key.String] == "" {
				result.Conversations[key.String] = id.String
			}
		}
	}
	return result, rows.Err()
}

func (s *Store) SetSourceIssueDismissed(ctx context.Context, provider, instance, key string, dismissed bool) error {
	if dismissed {
		_, err := s.db.ExecContext(ctx, `INSERT INTO dismissed_issues (provider, instance, key, dismissed_at)
			VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`, provider, instance, key, s.now())
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM dismissed_issues WHERE provider = ? AND instance = ? AND key = ?`, provider, instance, key)
	return err
}

func (s *Store) SaveSourceSnapshot(ctx context.Context, id string, snapshot json.RawMessage) (protocol.Task, error) {
	var task protocol.Task
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET source_snapshot = ?, updated_at = ? WHERE id = ?`,
			string(snapshot), s.now(), id); err != nil {
			return err
		}
		var err error
		task, err = findTask(ctx, tx, id)
		return err
	})
	return task, err
}
