package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"helico/internal/protocol"
)

func (s *Store) CreateSquadCallTask(ctx context.Context, task protocol.Task, callID, parentID, ref string, data json.RawMessage) (protocol.Task, error) {
	return s.saveTask(ctx, task.ID, true, func(current *protocol.Task, _ func(string) (protocol.Task, error)) error {
		current.Title, current.Details, current.Agent = task.Title, task.Details, task.Agent
		current.SquadID, current.Repos, current.Images = task.SquadID, task.Repos, task.Images
		return nil
	}, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO squad_calls(id, parent_id, ref, task_id, data)
			VALUES (?, ?, ?, ?, ?)`, callID, parentID, ref, task.ID, string(data))
		return err
	})
}

func (s *Store) SquadCalls(ctx context.Context, parentID string) ([]json.RawMessage, error) {
	if parentID != "" {
		return queryJSONRows(ctx, s.db, "SELECT data FROM squad_calls WHERE parent_id = ? ORDER BY rowid DESC", parentID)
	}
	return queryJSONRows(ctx, s.db, `SELECT call.data FROM squad_calls call
		LEFT JOIN tasks task ON task.id = call.task_id
		WHERE json_extract(call.data, '$.state') IN ('queued', 'starting', 'running', 'awaiting', 'paused')
			OR (json_extract(call.data, '$.state') = 'review' AND
				(task.id IS NULL OR task.status NOT IN ('review', 'done')))
		ORDER BY call.rowid`)
}

func (s *Store) AdditionalDelegationParents(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT call.parent_id FROM squad_calls call
		JOIN conversations chat ON chat.id = call.parent_id AND chat.archived_at IS NULL
		WHERE json_extract(call.data, '$.state') IN ('queued', 'starting', 'running')
			OR json_extract(call.data, '$.version') > json_extract(call.data, '$.deliveredVersion')
		UNION
		SELECT delivery.parent_id FROM delegation_deliveries delivery
		LEFT JOIN conversations chat ON chat.id = delivery.parent_id
		WHERE delivery.sent = 0 AND chat.archived_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var parents []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		parents = append(parents, id)
	}
	return parents, rows.Err()
}

func (s *Store) SquadCallForTask(ctx context.Context, taskID string) (json.RawMessage, error) {
	var data string
	err := s.db.QueryRowContext(ctx, "SELECT data FROM squad_calls WHERE task_id = ?", taskID).Scan(&data)
	return json.RawMessage(data), err
}

func (s *Store) SquadCall(ctx context.Context, id string) (json.RawMessage, error) {
	var data string
	err := s.db.QueryRowContext(ctx, "SELECT data FROM squad_calls WHERE id = ?", id).Scan(&data)
	return json.RawMessage(data), err
}

func (s *Store) SaveSquadCall(ctx context.Context, id string, data json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, "UPDATE squad_calls SET data = ? WHERE id = ?", string(data), id)
	return err
}
