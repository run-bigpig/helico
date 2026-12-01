package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"helico/internal/protocol"
)

type AgentCallWorktree struct {
	ID, ParentID, ConversationID, Dir string
	Open                              bool
}

func (s *Store) AgentCallWorktrees(ctx context.Context) ([]AgentCallWorktree, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, parent_id, data FROM agent_calls`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var calls []AgentCallWorktree
	for rows.Next() {
		var call AgentCallWorktree
		var raw string
		if err := rows.Scan(&call.ID, &call.ParentID, &raw); err != nil {
			return nil, err
		}
		var state struct {
			State, ConversationID string
			Worktree              *struct {
				Dir     string
				Removed bool
			}
		}
		if json.Unmarshal([]byte(raw), &state) == nil && state.Worktree != nil && !state.Worktree.Removed && state.Worktree.Dir != "" {
			call.ConversationID, call.Dir = state.ConversationID, state.Worktree.Dir
			call.Open = !slices.Contains([]string{"completed", "failed", "cancelled"}, state.State)
			calls = append(calls, call)
		}
	}
	return calls, rows.Err()
}

func (s *Store) MarkCallWorktreeRemoved(ctx context.Context, id string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE agent_calls SET data = json_set(data, '$.worktree.removed', json('true'), '$.updatedAt', ?)
			WHERE id = ? AND json_extract(data, '$.state') IN ('completed', 'failed', 'cancelled')`, s.now(), id)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return protocol.Reject("delegation-open", "委派还在进行")
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM agent_calls WHERE id = ? AND NOT EXISTS
			(SELECT 1 FROM conversations WHERE id = agent_calls.parent_id)`, id)
		return err
	})
}

func (s *Store) AgentProfiles(ctx context.Context) ([]json.RawMessage, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT data FROM agent_profiles ORDER BY rowid DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	profiles := []json.RawMessage{}
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if json.Valid([]byte(data)) {
			profiles = append(profiles, json.RawMessage(data))
		}
	}
	return profiles, rows.Err()
}

func (s *Store) AgentProfile(ctx context.Context, id string) (json.RawMessage, error) {
	var data string
	err := s.db.QueryRowContext(ctx, "SELECT data FROM agent_profiles WHERE id = ?", id).Scan(&data)
	return json.RawMessage(data), err
}

func (s *Store) SaveAgentProfile(ctx context.Context, id string, data json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO agent_profiles (id, data) VALUES (?, ?)
		ON CONFLICT (id) DO UPDATE SET data = excluded.data`, id, string(data))
	return err
}

func (s *Store) AgentProfileHasChannels(ctx context.Context, id string) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM channels WHERE profile_id = ?)", id).Scan(&found)
	return found, err
}

func (s *Store) AgentCall(ctx context.Context, id string) (json.RawMessage, error) {
	var data string
	err := s.db.QueryRowContext(ctx, "SELECT data FROM agent_calls WHERE id = ?", id).Scan(&data)
	return json.RawMessage(data), err
}

func (s *Store) SaveAgentCall(ctx context.Context, id, parent string, data json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO agent_calls(id, parent_id, data) VALUES (?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET data=excluded.data`, id, parent, string(data))
	return err
}

func (s *Store) PendingAgentCalls(ctx context.Context, includeUndelivered bool) ([]json.RawMessage, error) {
	return queryJSONRows(ctx, s.db, `SELECT data FROM agent_calls
		WHERE json_extract(data, '$.state') IN ('queued', 'starting', 'running', 'awaiting')
		OR (? AND json_extract(data, '$.delivered') = 0) ORDER BY rowid`, includeUndelivered)
}

func (s *Store) ConversationDelegation(ctx context.Context, parent string) (*ConversationDelegation, error) {
	var result ConversationDelegation
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(waiting), 0),
		COALESCE(MAX(writing), 0) FROM (
			SELECT json_extract(data, '$.state') = 'awaiting' AS waiting,
				json_extract(data, '$.readOnly') = 0 AND json_extract(data, '$.state') != 'queued'
				AND COALESCE(json_extract(data, '$.workspace'), 'shared') != 'worktree' AS writing
			FROM agent_calls WHERE parent_id = ? AND json_extract(data, '$.state') IN ('queued', 'starting', 'running', 'awaiting')
			UNION ALL
			SELECT json_extract(data, '$.state') IN ('awaiting', 'paused'), 0
			FROM squad_calls WHERE parent_id = ? AND json_extract(data, '$.state') IN ('queued', 'starting', 'running', 'awaiting', 'paused')
		)`, parent, parent).Scan(&result.Open, &result.Awaiting, &result.Writing)
	if err != nil || result.Open == 0 {
		return nil, err
	}
	return &result, nil
}

func (s *Store) UserTurnsSinceAgentCall(ctx context.Context, parent string, since int64) (int, error) {
	var turns int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM conversation_messages
		WHERE conversation_id = ? AND role = 'user' AND created_at > ? AND instr(event_key, 'agent-result:') = 0`,
		parent, since).Scan(&turns)
	return turns, err
}

func (s *Store) AgentCalls(ctx context.Context, parent string, read bool) (calls, changed []json.RawMessage, err error) {
	const list = `SELECT data FROM agent_calls WHERE parent_id = ? ORDER BY rowid`
	if !read {
		calls, err = queryJSONRows(ctx, s.db, list, parent)
		return calls, nil, err
	}
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		changed, err = queryJSONRows(ctx, tx, `UPDATE agent_calls
			SET data = json_set(data, '$.delivered', json('true'), '$.updatedAt', ?)
			WHERE parent_id = ? AND json_extract(data, '$.state') IN ('completed', 'failed', 'cancelled')
			AND json_extract(data, '$.delivered') = 0 RETURNING data`, s.now(), parent)
		if err == nil {
			calls, err = queryJSONRows(ctx, tx, list, parent)
		}
		return err
	})
	return calls, changed, err
}

func queryJSONRows(ctx context.Context, db queryer, query string, args ...any) ([]json.RawMessage, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	calls := []json.RawMessage{}
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if !json.Valid([]byte(data)) {
			return nil, errors.New("invalid stored JSON record")
		}
		calls = append(calls, json.RawMessage(data))
	}
	return calls, rows.Err()
}
