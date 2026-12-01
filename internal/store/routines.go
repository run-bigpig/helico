package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"helico/internal/protocol"
)

type Routine struct {
	ID          string          `json:"id"`
	Title       string          `json:"title"`
	Enabled     bool            `json:"enabled"`
	Schedule    json.RawMessage `json:"schedule"`
	Target      json.RawMessage `json:"target"`
	NextRunAt   *int64          `json:"nextRunAt"`
	LastFiredAt *int64          `json:"lastFiredAt"`
	Unread      int             `json:"unread"`
	LastRun     *ScheduledRun   `json:"lastRun"`
	CreatedAt   int64           `json:"createdAt"`
	UpdatedAt   int64           `json:"updatedAt"`
}

const routineUnread = "seen_at IS NULL AND (finished_at IS NOT NULL OR status = 'failed')"
const routineColumns = `id, title, enabled, schedule, target, next_run_at, last_fired_at, created_at, updated_at,
	(SELECT COUNT(*) FROM scheduled_runs WHERE routine_id = routines.id AND ` + routineUnread + `),
	(SELECT id FROM scheduled_runs WHERE routine_id = routines.id ORDER BY created_at DESC, rowid DESC LIMIT 1)`

func selectRoutines(ctx context.Context, db queryer, suffix string, args ...any) ([]Routine, error) {
	rows, err := db.QueryContext(ctx, "SELECT "+routineColumns+" FROM routines "+suffix, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	routines := []Routine{}
	var recent []*string
	for rows.Next() {
		var routine Routine
		var schedule, target string
		var last *string
		if err := rows.Scan(&routine.ID, &routine.Title, &routine.Enabled, &schedule, &target,
			&routine.NextRunAt, &routine.LastFiredAt, &routine.CreatedAt, &routine.UpdatedAt, &routine.Unread, &last); err != nil {
			return nil, err
		}
		routine.Schedule = readJSON(sql.NullString{String: schedule, Valid: true}, "null", "{", "routine schedule")
		routine.Target = readJSON(sql.NullString{String: target, Valid: true}, "null", "{", "routine target")
		routines, recent = append(routines, routine), append(recent, last)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i, id := range recent {
		if id != nil {
			last, err := findSchedule(ctx, db, *id)
			if err != nil {
				return nil, err
			}
			routines[i].LastRun = &last
		}
	}
	return routines, nil
}

func (s *Store) Routines(ctx context.Context) ([]Routine, error) {
	var routines []Routine
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		var err error
		routines, err = selectRoutines(ctx, tx, "ORDER BY created_at, rowid")
		return err
	})
	return routines, err
}

func findRoutine(ctx context.Context, db queryer, id string) (Routine, error) {
	routines, err := selectRoutines(ctx, db, "WHERE id = ?", id)
	if err != nil {
		return Routine{}, err
	}
	if len(routines) == 0 {
		return Routine{}, protocol.Reject("routine-not-found", "no routine "+id)
	}
	return routines[0], nil
}

func (s *Store) Routine(ctx context.Context, id string) (Routine, error) {
	var routine Routine
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		var err error
		routine, err = findRoutine(ctx, tx, id)
		return err
	})
	return routine, err
}

func (s *Store) WriteRoutine(ctx context.Context, id string, create bool, change func(*Routine) error) (Routine, error) {
	var routine Routine
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		routine = Routine{ID: id, CreatedAt: now, Enabled: true}
		if !create {
			var err error
			routine, err = findRoutine(ctx, tx, id)
			if err != nil {
				return err
			}
		}
		wasEnabled := routine.Enabled
		if err := change(&routine); err != nil {
			return err
		}
		routine.UpdatedAt = now
		if create {
			_, err := tx.ExecContext(ctx, `INSERT INTO routines (id,title,enabled,schedule,target,next_run_at,created_at,updated_at)
				VALUES (?,?,?,?,?,?,?,?)`, id, routine.Title, routine.Enabled, string(routine.Schedule),
				string(routine.Target), routine.NextRunAt, now, now)
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE routines SET title = ?, enabled = ?, schedule = ?, target = ?, next_run_at = ?,
			updated_at = ? WHERE id = ?`, routine.Title, routine.Enabled, string(routine.Schedule), string(routine.Target),
			routine.NextRunAt, now, id); err != nil {
			return err
		}
		if wasEnabled && !routine.Enabled {
			if _, err := tx.ExecContext(ctx, `UPDATE scheduled_runs SET status = 'cancelled', error = 'routine-paused',
				settled_at = ?, updated_at = ? WHERE routine_id = ? AND status = 'waiting'`, now, now, id); err != nil {
				return err
			}
			var err error
			routine, err = findRoutine(ctx, tx, id)
			return err
		}
		return nil
	})
	return routine, err
}

func (s *Store) DeleteRoutine(ctx context.Context, id string) ([]string, error) {
	var detached []string
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, "DELETE FROM routines WHERE id = ?", id)
		changed, err := changedRows(result, err)
		if err != nil {
			return err
		}
		if !changed {
			return protocol.Reject("routine-not-found", "no routine "+id)
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM scheduled_runs WHERE routine_id = ? AND status != 'starting'", id); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, "UPDATE conversations SET routine_id = NULL WHERE routine_id = ? RETURNING id", id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			detached = append(detached, id)
		}
		return rows.Err()
	})
	return detached, err
}

func (s *Store) RoutineRuns(ctx context.Context, id string, before float64, limit int) ([]ScheduledRun, error) {
	var runs []ScheduledRun
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM routines WHERE id = ?)", id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return protocol.Reject("routine-not-found", "no routine "+id)
		}
		var err error
		runs, err = selectSchedules(ctx, tx, `WHERE routine_id = ? AND created_at < ?
			ORDER BY created_at DESC, rowid DESC LIMIT ?`, id, before, limit)
		return err
	})
	return runs, err
}

func (s *Store) MarkRoutineSeen(ctx context.Context, id string, all bool) (bool, error) {
	where := "id = ? AND routine_id IS NOT NULL"
	if all {
		where = "routine_id = ?"
	}
	now := s.now()
	result, err := s.db.ExecContext(ctx, `UPDATE scheduled_runs SET seen_at = ?, updated_at = ?
		WHERE `+where+" AND "+routineUnread, now, now, id)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count != 0, err
}

// EnqueueRoutine atomically allocates the occurrence and advances the recurring clock.
func (s *Store) EnqueueRoutine(ctx context.Context, run ScheduledRun, expected, next *int64, manual bool) (ScheduledRun, bool, error) {
	var inserted bool
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		id := *run.RoutineID
		var blocking bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM scheduled_runs WHERE routine_id = ? AND
			(status IN ('waiting', 'starting') OR (status = 'started' AND finished_at IS NULL)))`, id).Scan(&blocking); err != nil {
			return err
		}
		if manual && blocking {
			return protocol.Reject("previous-running", "the last run of this routine has not ended")
		}
		now := s.now()
		query := "UPDATE routines SET last_fired_at = ?, updated_at = ? WHERE id = ?"
		args := []any{now, now, id}
		if !manual {
			query = `UPDATE routines SET last_fired_at = ?, updated_at = ?, next_run_at = ?
				WHERE id = ? AND enabled = 1 AND next_run_at IS ?`
			args = []any{now, now, next, id, expected}
		}
		result, err := tx.ExecContext(ctx, query, args...)
		changed, err := changedRows(result, err)
		if err != nil || !changed {
			return err
		}
		if blocking {
			run.Status, run.Error, run.SettledAt = "cancelled", new("previous-running"), &now
		} else if manual {
			run.Status = "starting"
		} else {
			run.Status = "waiting"
		}
		result, err = tx.ExecContext(ctx, `INSERT INTO scheduled_runs (id,target,title,agent,position,status,error,
			settled_at,created_at,updated_at,routine_id,due_at) VALUES (?,?,?,?,(SELECT COALESCE(MAX(position),0)+1 FROM scheduled_runs),
			?,?,?,?,?,?,?) ON CONFLICT(routine_id, due_at) WHERE routine_id IS NOT NULL DO NOTHING`,
			run.ID, string(run.Target), run.Title, run.Agent, run.Status, run.Error, run.SettledAt, now, now, id, run.DueAt)
		inserted, err = changedRows(result, err)
		if err == nil && inserted {
			run.CreatedAt = now
		}
		return err
	})
	return run, inserted, err
}

func (s *Store) UnfinishedRoutineRuns(ctx context.Context) ([]ScheduledRun, error) {
	return selectSchedules(ctx, s.db, `WHERE routine_id IS NOT NULL AND status = 'started'
		AND (finished_at IS NULL OR outcome = 'awaiting')`)
}

func (s *Store) SetRoutineOutcome(ctx context.Context, id, outcome string, at int64, problem *string) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE scheduled_runs SET finished_at = ?, outcome = ?, error = COALESCE(?, error),
		seen_at = CASE WHEN outcome = 'awaiting' AND ? <> 'awaiting' THEN NULL ELSE seen_at END, updated_at = ?
		WHERE id = ? AND routine_id IS NOT NULL AND status IN ('starting', 'started')
		AND (finished_at IS NULL OR (outcome = 'awaiting' AND ? <> 'awaiting'))`, at, outcome, problem, outcome, s.now(), id, outcome)
	return changedRows(result, err)
}

func (s *Store) DueRoutines(ctx context.Context, at int64) ([]Routine, error) {
	var routines []Routine
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		var err error
		routines, err = selectRoutines(ctx, tx, "WHERE enabled = 1 AND next_run_at <= ? ORDER BY next_run_at, rowid", at)
		return err
	})
	return routines, err
}

func (s *Store) SetRoutineClock(ctx context.Context, id string, previous, next *int64, enabled bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE routines SET enabled = ?, next_run_at = ?, updated_at = ?
		WHERE id = ? AND enabled = 1 AND next_run_at IS ?`, enabled, next, s.now(), id, previous)
	return err
}
