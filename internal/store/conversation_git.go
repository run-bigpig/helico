package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
)

func (s *Store) RecordConversationGitChange(ctx context.Context, id string, branches, starts map[string]string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		var oldBranches, oldStarts sql.NullString
		err := tx.QueryRowContext(ctx, "SELECT switched_branches, project_starts FROM conversations WHERE id = ?", id).Scan(&oldBranches, &oldStarts)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		read := func(raw sql.NullString) map[string]string {
			values := make(map[string]string)
			_ = json.Unmarshal([]byte(raw.String), &values)
			if values == nil {
				return make(map[string]string)
			}
			return values
		}
		currentBranches, currentStarts := read(oldBranches), read(oldStarts)
		maps.Copy(currentBranches, branches)
		maps.Copy(currentStarts, starts)
		branchJSON, _ := json.Marshal(currentBranches)
		startJSON, _ := json.Marshal(currentStarts)
		_, err = tx.ExecContext(ctx, "UPDATE conversations SET switched_branches = ?, project_starts = ? WHERE id = ?",
			string(branchJSON), string(startJSON), id)
		return err
	})
}

func (s *Store) ConversationGitBranches(ctx context.Context, id string) (map[string]string, string, error) {
	var raw string
	if err := s.db.QueryRowContext(ctx, "SELECT switched_branches FROM conversations WHERE id = ?", id).Scan(&raw); err != nil {
		return nil, "", err
	}
	var branches map[string]string
	_ = json.Unmarshal([]byte(raw), &branches)
	return branches, raw, nil
}

func (s *Store) ClearConversationGitBranches(ctx context.Context, id, recorded string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE conversations SET switched_branches = '{}' WHERE id = ? AND switched_branches = ?",
		id, recorded)
	return err
}
