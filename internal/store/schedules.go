package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"helico/internal/protocol"
)

// ScheduledRun uses the helico wire fields while retaining queue metadata internally.
type ScheduledRun struct {
	ID             string          `json:"id"`
	Target         json.RawMessage `json:"target"`
	Title          string          `json:"title"`
	Agent          string          `json:"agent"`
	NotBefore      *float64        `json:"notBefore"`
	ResetsAt       *int64          `json:"resetsAt"`
	HeldBy         *string         `json:"heldBy"`
	Status         string          `json:"status"`
	ConversationID *string         `json:"conversationId"`
	Attempts       int             `json:"attempts"`
	Error          *string         `json:"error"`
	CreatedAt      int64           `json:"createdAt"`
	SettledAt      *int64          `json:"settledAt"`
	RoutineID      *string         `json:"routineId"`
	DueAt          *int64          `json:"dueAt"`
	FinishedAt     *int64          `json:"finishedAt"`
	Outcome        *string         `json:"outcome"`
	SeenAt         *int64          `json:"seenAt"`
	CheckAt        *int64          `json:"-"`
	UpdatedAt      int64           `json:"-"`
}

const scheduleColumns = `id, target, title, agent, not_before, resets_at, held_by, status,
	conversation_id, attempts, error, created_at, settled_at, routine_id, due_at, finished_at,
	outcome, seen_at, check_at, updated_at`

const openSchedules = "status IN ('waiting', 'starting')"

func scanSchedule(row interface{ Scan(...any) error }) (ScheduledRun, error) {
	var run ScheduledRun
	var target string
	err := row.Scan(&run.ID, &target, &run.Title, &run.Agent, &run.NotBefore, &run.ResetsAt, &run.HeldBy, &run.Status,
		&run.ConversationID, &run.Attempts, &run.Error, &run.CreatedAt, &run.SettledAt, &run.RoutineID,
		&run.DueAt, &run.FinishedAt, &run.Outcome, &run.SeenAt, &run.CheckAt, &run.UpdatedAt)
	run.Target = json.RawMessage(target)
	if !json.Valid(run.Target) {
		run.Target = json.RawMessage("null")
	}
	return run, err
}

func selectSchedules(ctx context.Context, db queryer, suffix string, args ...any) ([]ScheduledRun, error) {
	rows, err := db.QueryContext(ctx, "SELECT "+scheduleColumns+" FROM scheduled_runs "+suffix, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := []ScheduledRun{}
	for rows.Next() {
		run, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

func (s *Store) ScheduleList(ctx context.Context) ([]ScheduledRun, error) {
	const day = 24 * 60 * 60 * 1000
	now := s.now()
	return selectSchedules(ctx, s.db, `WHERE `+openSchedules+` OR id IN (
		SELECT id FROM (
			SELECT id, target, settled_at, rowid FROM scheduled_runs
			WHERE NOT `+openSchedules+` AND routine_id IS NULL AND settled_at > ?
			ORDER BY settled_at DESC, rowid LIMIT 200
		)
		WHERE settled_at > ? OR CASE WHEN json_valid(target) THEN target ->> '$.kind' END IS NOT 'resume'
		ORDER BY settled_at DESC, rowid LIMIT 50)
		ORDER BY NOT `+openSchedules+`, CASE WHEN `+openSchedules+` THEN position ELSE -settled_at END, rowid`, now-7*day, now-day)
}

func (s *Store) OpenScheduledRuns(ctx context.Context) ([]ScheduledRun, error) {
	return selectSchedules(ctx, s.db, "WHERE "+openSchedules+" ORDER BY position, rowid")
}

func (s *Store) RecentStartedSchedules(ctx context.Context, since int64) ([]ScheduledRun, error) {
	return selectSchedules(ctx, s.db, `WHERE status = 'started' AND released_at IS NULL AND settled_at > ?
		AND conversation_id IS NOT NULL ORDER BY settled_at, rowid`, since)
}

func (s *Store) OpenScheduleCount(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduled_runs WHERE "+openSchedules).Scan(&count)
	return count, err
}

func findSchedule(ctx context.Context, db queryer, id string) (ScheduledRun, error) {
	runs, err := selectSchedules(ctx, db, "WHERE id = ?", id)
	if err != nil {
		return ScheduledRun{}, err
	}
	if len(runs) == 0 {
		return ScheduledRun{}, protocol.Reject("schedule-not-found", "no scheduled run "+id)
	}
	return runs[0], nil
}

func (s *Store) InsertSchedule(ctx context.Context, run ScheduledRun, taskID, conversationID string) (ScheduledRun, error) {
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		if taskID != "" {
			var target struct{ AfterDependencies bool }
			if json.Unmarshal(run.Target, &target) == nil && target.AfterDependencies {
				var armed bool
				err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id = ? AND status = 'pending'
					AND auto_run = 1 AND EXISTS(SELECT 1 FROM task_dependencies WHERE task_id = tasks.id))`, taskID).Scan(&armed)
				if err != nil {
					return err
				}
				if !armed {
					return protocol.Reject("auto-run-cancelled", "auto-run-cancelled")
				}
			}
			var exists bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM scheduled_runs WHERE `+openSchedules+`
				AND CASE WHEN json_valid(target) THEN target ->> '$.kind' = 'task' AND target ->> '$.taskId' = ? END)`, taskID).Scan(&exists)
			if err != nil {
				return err
			}
			if exists {
				return protocol.Reject("already-scheduled", "this task is already scheduled")
			}
		}
		now := s.now()
		if conversationID != "" {
			var id, stageID, itemID string
			err := tx.QueryRowContext(ctx, `SELECT id, target ->> '$.stageId', target ->> '$.itemId' FROM scheduled_runs
				WHERE status = 'waiting' AND CASE WHEN json_valid(target) THEN target ->> '$.kind' = 'resume'
				AND target ->> '$.conversationId' = ? AND json_type(target, '$.stageId') = 'text'
				AND json_type(target, '$.itemId') = 'text' END ORDER BY position, rowid LIMIT 1`, conversationID).Scan(&id, &stageID, &itemID)
			if err == nil {
				if _, err := tx.ExecContext(ctx, `UPDATE scheduled_runs SET target = json_remove(json_set(?, '$.resumes',
					json_object('stageId', ?, 'itemId', ?)), '$.plan'), not_before = ?, check_at = NULL,
					resets_at = NULL, attempts = 0, error = NULL, updated_at = ? WHERE id = ?`,
					string(run.Target), stageID, itemID, run.NotBefore, now, id); err != nil {
					return err
				}
				run, err = findSchedule(ctx, tx, id)
				return err
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO scheduled_runs(id,target,title,agent,not_before,position,status,created_at,updated_at,routine_id,due_at)
			VALUES (?,?,?,?,?,(SELECT COALESCE(MAX(position),0)+1 FROM scheduled_runs),'waiting',?,?,?,?)`,
			run.ID, string(run.Target), run.Title, run.Agent, run.NotBefore, now, now, run.RoutineID, run.DueAt)
		if err == nil {
			run, err = findSchedule(ctx, tx, run.ID)
		}
		return err
	})
	return run, err
}

// EditSchedule serializes read-modify-write edits with claims and other edits.
func (s *Store) EditSchedule(ctx context.Context, id string, change func(*ScheduledRun) error) (ScheduledRun, error) {
	var run ScheduledRun
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		var err error
		run, err = findSchedule(ctx, tx, id)
		if err != nil {
			return err
		}
		if run.Status != "waiting" {
			return protocol.Reject("schedule-settled", "this run is no longer waiting")
		}
		if err := change(&run); err != nil {
			return err
		}
		if run.Status == "cancelled" {
			run.SettledAt, run.Error = new(s.now()), nil
			if err := disarmScheduleTask(ctx, tx, run.Target, s.now(), false); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE scheduled_runs SET not_before = ?, target = ?, check_at = ?, status = ?,
			error = ?, settled_at = ?, updated_at = ? WHERE id = ?`, run.NotBefore, string(run.Target), run.CheckAt,
			run.Status, run.Error, run.SettledAt, s.now(), id)
		return err
	})
	return run, err
}

func (s *Store) ReorderSchedules(ctx context.Context, ids []string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		open, err := selectSchedules(ctx, tx, "WHERE "+openSchedules+" ORDER BY position, rowid")
		if err != nil {
			return err
		}
		available := make(map[string]bool, len(open))
		for _, run := range open {
			available[run.ID] = true
		}
		order := make([]string, 0, len(open))
		named := make(map[string]bool, len(ids))
		for _, id := range ids {
			if available[id] {
				named[id] = true
				order = append(order, id)
			}
		}
		for _, run := range open {
			if !named[run.ID] {
				order = append(order, run.ID)
			}
		}
		for index, id := range order {
			if _, err := tx.ExecContext(ctx, "UPDATE scheduled_runs SET position = ?, updated_at = ? WHERE id = ?", index+1, s.now(), id); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) ClaimSchedule(ctx context.Context, id, agent string, manual bool) (ScheduledRun, bool, error) {
	var run ScheduledRun
	var claimed bool
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		result, err := tx.ExecContext(ctx, `UPDATE scheduled_runs SET status = 'starting', agent = ?, held_by = NULL, updated_at = ?
			WHERE id = ? AND status = 'waiting' AND (? OR ((not_before IS NULL OR not_before <= ?) AND
			(check_at IS NULL OR check_at <= ?) AND NOT EXISTS
			(SELECT 1 FROM scheduled_runs WHERE status = 'starting' AND agent = ?)))`, agent, now, id, manual, now, now, agent)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		claimed = changed == 1
		run, err = findSchedule(ctx, tx, id)
		return err
	})
	return run, claimed, err
}

func (s *Store) SaveScheduleState(ctx context.Context, run ScheduledRun, previous string) (bool, error) {
	var changed bool
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		var result sql.Result
		var err error
		if previous == "waiting" {
			result, err = tx.ExecContext(ctx, `UPDATE scheduled_runs SET status = ?, agent = ?, error = ?,
				settled_at = ?, held_by = ?, updated_at = ? WHERE id = ? AND status = 'waiting'
				AND (target = ? OR 'null' = ? AND NOT json_valid(target))`, run.Status, run.Agent, run.Error,
				run.SettledAt, run.HeldBy, now, run.ID, string(run.Target), string(run.Target))
		} else {
			result, err = tx.ExecContext(ctx, `UPDATE scheduled_runs SET status = ?, agent = ?, conversation_id = ?,
				check_at = ?, attempts = ?, error = ?, settled_at = ?, held_by = ?, updated_at = ?
				WHERE id = ? AND status = ?`, run.Status, run.Agent, run.ConversationID, run.CheckAt, run.Attempts,
				run.Error, run.SettledAt, run.HeldBy, now, run.ID, previous)
		}
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		changed = count == 1
		if err == nil && changed && run.Status != "waiting" && run.Status != "starting" {
			err = disarmScheduleTask(ctx, tx, run.Target, now, true)
		}
		return err
	})
	return changed, err
}

func disarmScheduleTask(ctx context.Context, tx *sql.Tx, target json.RawMessage, now int64, onlyAutomatic bool) error {
	var task struct {
		Kind, TaskID      string
		AfterDependencies bool
	}
	if json.Unmarshal(target, &task) != nil || task.Kind != "task" || onlyAutomatic && !task.AfterDependencies {
		return nil
	}
	_, err := tx.ExecContext(ctx, "UPDATE tasks SET auto_run = 0, updated_at = ? WHERE id = ? AND auto_run = 1", now, task.TaskID)
	return err
}

func (s *Store) ArmedScheduleTasks(ctx context.Context) ([]protocol.Task, error) {
	var tasks []protocol.Task
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		var err error
		tasks, err = selectTasks(ctx, tx, ` WHERE status = 'pending' AND auto_run = 1 ORDER BY created_at, rowid`)
		return err
	})
	return tasks, err
}

func (s *Store) ReleaseScheduledConversation(ctx context.Context, id string, at int64) (bool, bool, error) {
	var cancelled, released bool
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		var err error
		cancelled, err = changedRows(tx.ExecContext(ctx, `UPDATE scheduled_runs SET status = 'cancelled',
			error = 'user-continued', settled_at = ?, updated_at = ? WHERE status = 'waiting' AND created_at < ?
			AND CASE WHEN json_valid(target) THEN target ->> '$.kind' = 'resume'
			AND target ->> '$.conversationId' = ? END`, now, now, at, id))
		if err != nil {
			return err
		}
		released, err = changedRows(tx.ExecContext(ctx, `UPDATE scheduled_runs SET released_at = ?, updated_at = ?
			WHERE released_at IS NULL AND status = 'started' AND conversation_id = ? AND settled_at < ?`, at, now, id, at))
		return err
	})
	return cancelled, released, err
}

func (s *Store) ClearSchedules(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM scheduled_runs WHERE NOT "+openSchedules+" AND routine_id IS NULL")
	return err
}

func (s *Store) ScheduledRun(ctx context.Context, id string) (ScheduledRun, error) {
	return findSchedule(ctx, s.db, id)
}

func (s *Store) DeferScheduleForQuota(ctx context.Context, id, agent string, resetsAt *int64, checkAt int64) (bool, error) {
	return changedRows(s.db.ExecContext(ctx, `UPDATE scheduled_runs SET agent = ?, resets_at = ?, check_at = ?,
		held_by = NULL, updated_at = ? WHERE id = ? AND status = 'waiting' AND
		(resets_at IS NOT ? OR check_at IS NOT ? OR held_by IS NOT NULL OR agent IS NOT ?)`,
		agent, resetsAt, checkAt, s.now(), id, resetsAt, checkAt, agent))
}

func (s *Store) ClearScheduleQuotaWait(ctx context.Context, run ScheduledRun) (bool, error) {
	return changedRows(s.db.ExecContext(ctx, `UPDATE scheduled_runs SET resets_at = NULL, check_at = NULL, updated_at = ?
		WHERE id = ? AND status = 'waiting' AND error IS NULL AND check_at IS ? AND updated_at = ?`,
		s.now(), run.ID, run.CheckAt, run.UpdatedAt))
}
