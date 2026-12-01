package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"helico/internal/protocol"
)

func (s *Store) Squads(ctx context.Context) ([]json.RawMessage, error) {
	return queryJSONRows(ctx, s.db, `SELECT data FROM squads ORDER BY rowid DESC`)
}

func (s *Store) Squad(ctx context.Context, id string) (json.RawMessage, error) {
	var data string
	err := s.db.QueryRowContext(ctx, `SELECT data FROM squads WHERE id = ?`, id).Scan(&data)
	return json.RawMessage(data), err
}

func (s *Store) AssignSquadTask(ctx context.Context, task protocol.Task, runID string, run json.RawMessage) (protocol.Task, error) {
	var saved protocol.Task
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		current, err := findTask(ctx, tx, task.ID)
		if err != nil {
			return err
		}
		if current.Status != task.Status {
			return protocol.Reject("not-pending", "任务状态已变更")
		}
		now := s.now()
		_, err = tx.ExecContext(ctx, `UPDATE tasks SET squad_id = ?, agent = ?, status = 'pending',
			launch = ?, plan = NULLIF(?, 'null'), awaiting_input = 0, updated_at = ? WHERE id = ?`,
			task.SquadID, task.Agent, string(task.Launch), string(task.Plan), now, task.ID)
		if err != nil {
			return err
		}
		saved, err = findTask(ctx, tx, task.ID)
		if err != nil {
			return err
		}
		if err := recordDashboardRunTransition(ctx, tx, current.Status, saved, now); err != nil {
			return err
		}
		if runID != "" {
			_, err = tx.ExecContext(ctx, `INSERT INTO squad_runs (id, task_id, data) VALUES (?, ?, ?)`, runID, task.ID, string(run))
		}
		return err
	})
	return saved, err
}

func (s *Store) SaveSquadRun(ctx context.Context, id string, data json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `UPDATE squad_runs SET data = ? WHERE id = ?`, string(data), id)
	return err
}

func (s *Store) RunningSquadRuns(ctx context.Context) ([]json.RawMessage, error) {
	return queryJSONRows(ctx, s.db, `SELECT data FROM squad_runs WHERE json_extract(data, '$.state') = 'running'
		OR json_extract(data, '$.stopPending') = 1 ORDER BY rowid`)
}

func (s *Store) SetSquadWaiting(ctx context.Context, taskID string, waiting bool) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE tasks SET awaiting_input = ?, updated_at = ?
		WHERE id = ? AND status = 'running' AND awaiting_input != ?`, waiting, s.now(), taskID, waiting)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count > 0, err
}

func (s *Store) ReviewSquadTask(ctx context.Context, taskID, runID string, run json.RawMessage) (protocol.Task, error) {
	var task protocol.Task
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		current, err := findTask(ctx, tx, taskID)
		if err != nil {
			return err
		}
		if current.Status != protocol.Running {
			return protocol.Reject("not-running", "not-running")
		}
		now := s.now()
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET status = 'review', awaiting_input = 0, updated_at = ? WHERE id = ?`, now, taskID); err != nil {
			return err
		}
		task, err = findTask(ctx, tx, taskID)
		if err != nil {
			return err
		}
		if err := recordDashboardRunTransition(ctx, tx, current.Status, task, now); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE squad_runs SET data = ? WHERE id = ? AND task_id = ?`, string(run), runID, taskID)
		return err
	})
	return task, err
}

func (s *Store) CreateSquad(ctx context.Context, id string, data json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO squads (id, data) VALUES (?, ?)`, id, string(data))
	return err
}

func (s *Store) UpdateSquad(ctx context.Context, id string, fields json.RawMessage, now int64) (json.RawMessage, error) {
	var data string
	err := s.db.QueryRowContext(ctx, `UPDATE squads SET data = json_set(json_patch(data, ?), '$.updatedAt', ?)
		WHERE id = ? RETURNING data`, string(fields), now, id).Scan(&data)
	return json.RawMessage(data), err
}

func (s *Store) ArchiveSquad(ctx context.Context, id string, archivedAt *int64, now int64) (json.RawMessage, error) {
	var data string
	err := s.db.QueryRowContext(ctx, `UPDATE squads SET data = json_set(data, '$.archivedAt', ?, '$.updatedAt', ?)
		WHERE id = ? RETURNING data`, archivedAt, now, id).Scan(&data)
	return json.RawMessage(data), err
}

func (s *Store) SquadRuns(ctx context.Context, taskID string) ([]json.RawMessage, error) {
	return queryJSONRows(ctx, s.db, `SELECT data FROM squad_runs WHERE task_id = ? ORDER BY rowid DESC`, taskID)
}

func (s *Store) ActiveSquadRuns(ctx context.Context) ([]json.RawMessage, error) {
	return queryJSONRows(ctx, s.db, `SELECT run.data FROM tasks AS task
		JOIN squad_runs AS run ON run.rowid = (
			SELECT rowid FROM squad_runs WHERE task_id = task.id ORDER BY rowid DESC LIMIT 1
		)
		WHERE task.status NOT IN ('done', 'abandoned') AND json_extract(run.data, '$.state') != 'cancelled'
		ORDER BY task.updated_at DESC`)
}

func (s *Store) LatestSquadRun(ctx context.Context, taskID string) (json.RawMessage, error) {
	var data string
	err := s.db.QueryRowContext(ctx, `SELECT data FROM squad_runs WHERE task_id = ? ORDER BY rowid DESC LIMIT 1`, taskID).Scan(&data)
	return json.RawMessage(data), err
}

func (s *Store) SquadRun(ctx context.Context, id string) (json.RawMessage, error) {
	var data string
	err := s.db.QueryRowContext(ctx, `SELECT data FROM squad_runs WHERE id = ?`, id).Scan(&data)
	return json.RawMessage(data), err
}

func (s *Store) SetSquadRunLeader(ctx context.Context, id, conversationID string, updatedAt int64) (json.RawMessage, error) {
	var data string
	err := s.db.QueryRowContext(ctx, `UPDATE squad_runs SET data = json_set(data, '$.leaderConversationId', ?, '$.updatedAt', ?)
		WHERE id = ? AND json_extract(data, '$.leaderConversationId') IS NULL RETURNING data`, conversationID, updatedAt, id).Scan(&data)
	return json.RawMessage(data), err
}
