package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"helico/internal/protocol"
)

// CleanedWorktree is the recovery record stored in helico SQLite databases.
type CleanedWorktree struct {
	Dir    string  `json:"dir"`
	Repo   string  `json:"repo"`
	Branch *string `json:"branch"`
	Head   string  `json:"head"`
}

func (s *Store) IdleConversations(ctx context.Context, before int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM conversations WHERE archived_at IS NULL AND pinned_at IS NULL
		AND task_id IS NULL AND discussion_id IS NULL AND squad_run_id IS NULL AND helper_of IS NULL
		AND parent_conversation_id IS NULL AND channel IS NULL AND MAX(updated_at, COALESCE(restored_at, 0)) < ? ORDER BY updated_at`, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) ArchiveMembers(ctx context.Context, id string, archived bool) (children, helpers []string, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, helper_of = ? FROM conversations
		WHERE helper_of = ? OR (parent_conversation_id = ? AND (archived_at IS NOT NULL) <> ?)
		ORDER BY rowid`, id, id, id, archived)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var member string
		var helper sql.NullBool
		if err := rows.Scan(&member, &helper); err != nil {
			return nil, nil, err
		}
		if helper.Bool {
			helpers = append(helpers, member)
		} else {
			children = append(children, member)
		}
	}
	return children, helpers, rows.Err()
}

func (s *Store) SetConversationArchived(ctx context.Context, id string, members, helpers []string, archived bool, failed []CleanedWorktree) error {
	ids, err := json.Marshal(members)
	if err != nil {
		return err
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		if archived {
			if err := deleteStoppedChats(ctx, tx, helpers); err != nil {
				return err
			}
			result, err := tx.ExecContext(ctx, `UPDATE conversations SET archived_at = COALESCE(archived_at, ?)
				WHERE id IN (SELECT value FROM json_each(?)) AND session_id IS NULL`, now, string(ids))
			if err != nil {
				return err
			}
			count, err := result.RowsAffected()
			if err == nil && count != int64(len(members)) {
				return protocol.Reject("conversation-running", "a conversation could not be archived")
			}
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE conversations SET archived_at = NULL, restored_at = ?
			WHERE id IN (SELECT value FROM json_each(?)) AND archived_at IS NOT NULL`, now, string(ids)); err != nil {
			return err
		}
		return saveCleanedWorktrees(ctx, tx, id, failed)
	})
}

func readCleanedWorktrees(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) ([]CleanedWorktree, error) {
	var raw string
	if err := db.QueryRowContext(ctx, "SELECT cleaned_worktrees FROM conversations WHERE id = ?", id).Scan(&raw); err != nil {
		return nil, err
	}
	var worktrees []CleanedWorktree
	if err := json.Unmarshal([]byte(raw), &worktrees); err != nil {
		return nil, nil // Older readers also treat malformed recovery data as empty.
	}
	return worktrees, nil
}

func (s *Store) CleanedWorktrees(ctx context.Context, id string) ([]CleanedWorktree, error) {
	return readCleanedWorktrees(ctx, s.db, id)
}

func saveCleanedWorktrees(ctx context.Context, tx *sql.Tx, id string, entries []CleanedWorktree) error {
	if entries == nil {
		entries = []CleanedWorktree{}
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE conversations SET cleaned_worktrees = ? WHERE id = ?", string(raw), id)
	return err
}

// Remember the checkout before Git removes it so a restart can still restore it.
func (s *Store) RememberCleanedWorktree(ctx context.Context, ids []string, worktree CleanedWorktree) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			entries, err := readCleanedWorktrees(ctx, tx, id)
			if err != nil {
				return err
			}
			entries = slices.DeleteFunc(entries, func(entry CleanedWorktree) bool { return entry.Dir == worktree.Dir })
			if err := saveCleanedWorktrees(ctx, tx, id, append(entries, worktree)); err != nil {
				return err
			}
		}
		return nil
	})
}
