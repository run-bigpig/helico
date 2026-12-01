package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

type ScheduleLimitRef struct {
	StageID string `json:"stageId"`
	ItemID  string `json:"itemId"`
}

const scheduleLimitMatch = `CASE WHEN json_valid(target) THEN target ->> '$.conversationId' = ?
	AND ((target ->> '$.kind' = 'resume' AND target ->> '$.stageId' = ? AND target ->> '$.itemId' = ?)
	OR (target ->> '$.resumes.stageId' = ? AND target ->> '$.resumes.itemId' = ?)) END`

func scheduleForLimit(ctx context.Context, db queryer, id string, ref ScheduleLimitRef) (*ScheduledRun, error) {
	runs, err := selectSchedules(ctx, db, "WHERE "+scheduleLimitMatch+" ORDER BY created_at DESC, rowid DESC LIMIT 1",
		id, ref.StageID, ref.ItemID, ref.StageID, ref.ItemID)
	if err != nil || len(runs) == 0 {
		return nil, err
	}
	return &runs[0], nil
}

func (s *Store) ScheduleForLimit(ctx context.Context, id string, ref ScheduleLimitRef) (*ScheduledRun, error) {
	return scheduleForLimit(ctx, s.db, id, ref)
}

type LimitResumeInput struct {
	ID, ConversationID, Title, Agent string
	Limit                            ScheduleLimitRef
	ResetsAt                         *int64
	ReportedAt                       int64
	Reason                           string
	SwitchedTo                       string
	Rearm, HoldForRetry              bool
}

// The limit reference and queue action are decided together so replay and client
// requests cannot open a second run for the same failed turn.
func (s *Store) PlanLimitResume(ctx context.Context, input LimitResumeInput) (*ScheduledRun, []ScheduledRun, bool, error) {
	var run *ScheduledRun
	var superseded []ScheduledRun
	var changed bool
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		prior, err := scheduleForLimit(ctx, tx, input.ConversationID, input.Limit)
		if err != nil {
			return err
		}
		run = prior
		if prior != nil {
			switch prior.Status {
			case "waiting", "starting", "started":
				return nil
			default:
				if !input.Rearm {
					return nil
				}
			}
		}
		now := s.now()
		// A replay of an old log should show the limit without scheduling new work.
		if !input.Rearm && input.ReportedAt < now-5*60*1000 {
			return nil
		}
		const byConversation = `CASE WHEN json_valid(target) THEN target ->> '$.conversationId' = ? END`
		queued, err := selectSchedules(ctx, tx, "WHERE status = 'waiting' AND "+byConversation+" ORDER BY position, rowid", input.ConversationID)
		if err != nil {
			return err
		}
		for _, earlier := range queued {
			var target struct{ Kind string }
			_ = json.Unmarshal(earlier.Target, &target)
			if target.Kind != "conversation" {
				continue
			}
			if _, err := tx.ExecContext(ctx, `UPDATE scheduled_runs SET target = json_remove(json_set(target, '$.resumes',
				json_object('stageId', ?, 'itemId', ?)), '$.plan'), updated_at = ? WHERE id = ?`,
				input.Limit.StageID, input.Limit.ItemID, now, earlier.ID); err != nil {
				return err
			}
			bound, err := findSchedule(ctx, tx, earlier.ID)
			run, superseded, changed = &bound, []ScheduledRun{earlier}, true
			return err
		}
		for _, earlier := range queued {
			if _, err := tx.ExecContext(ctx, `UPDATE scheduled_runs SET status = 'cancelled', error = 'superseded',
				settled_at = ?, updated_at = ? WHERE id = ?`, now, now, earlier.ID); err != nil {
				return err
			}
		}
		superseded = queued
		var relimited bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM scheduled_runs
			WHERE (status = 'starting' OR (status = 'started' AND settled_at > ?))
			AND CASE WHEN json_valid(target) THEN target ->> '$.kind' = 'resume' AND target ->> '$.conversationId' = ? END)`,
			now-2*60*1000, input.ConversationID).Scan(&relimited)
		if err != nil {
			return err
		}
		var notBefore, checkAt, settledAt *int64
		if input.SwitchedTo != "" {
			notBefore = nil
		} else if relimited {
			notBefore = new(now + 15*60*1000)
		} else if input.ResetsAt != nil {
			notBefore = new(*input.ResetsAt + 5000)
		}
		if input.HoldForRetry {
			checkAt = new(now + 60*1000)
		}
		status := "waiting"
		var problem *string
		if input.Reason != "" {
			status, problem, settledAt = "cancelled", &input.Reason, &now
		}
		target := map[string]string{"kind": "resume", "conversationId": input.ConversationID, "stageId": input.Limit.StageID, "itemId": input.Limit.ItemID}
		if input.SwitchedTo != "" {
			target["switchedTo"] = input.SwitchedTo
		}
		encoded, err := json.Marshal(target)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO scheduled_runs
			(id,target,title,agent,not_before,check_at,resets_at,position,status,error,created_at,updated_at,settled_at)
			VALUES (?,?,?,?,?,?,?,
				(SELECT COALESCE(MIN(position),1)-1 FROM scheduled_runs WHERE `+openSchedules+`),?,?,?,?,?)`,
			input.ID, string(encoded), input.Title, input.Agent,
			notBefore, checkAt, input.ResetsAt, status, problem, now, now, settledAt)
		if err != nil {
			return err
		}
		inserted, err := findSchedule(ctx, tx, input.ID)
		run, changed = &inserted, true
		return err
	})
	return run, superseded, changed, err
}

func (s *Store) DisableLimitResume(ctx context.Context, conversationID string, ref ScheduleLimitRef) (bool, error) {
	var changed bool
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		run, err := scheduleForLimit(ctx, tx, conversationID, ref)
		if err != nil || run == nil || run.Status != "waiting" {
			return err
		}
		var target struct{ Kind string }
		_ = json.Unmarshal(run.Target, &target)
		now := s.now()
		if target.Kind == "resume" {
			changed, err = changedRows(tx.ExecContext(ctx, `UPDATE scheduled_runs SET status = 'cancelled',
				error = 'auto-continue-off', settled_at = ?, updated_at = ? WHERE id = ?`, now, now, run.ID))
		} else {
			changed, err = changedRows(tx.ExecContext(ctx, `UPDATE scheduled_runs SET target = json_remove(target, '$.resumes'),
				updated_at = ? WHERE id = ?`, now, run.ID))
		}
		return err
	})
	return changed, err
}

func (s *Store) ResumeSchedules(ctx context.Context, id string) ([]ScheduledRun, error) {
	return selectSchedules(ctx, s.db, `WHERE CASE WHEN json_valid(target)
		THEN target ->> '$.kind' = 'resume' AND target ->> '$.conversationId' = ? END ORDER BY created_at, rowid`, id)
}

func (s *Store) ReleaseConfirmedScheduleQuota(ctx context.Context, run ScheduledRun) (bool, error) {
	if run.ResetsAt == nil || run.NotBefore == nil || *run.NotBefore != float64(*run.ResetsAt+5000) {
		return false, nil
	}
	return changedRows(s.db.ExecContext(ctx, `UPDATE scheduled_runs SET not_before = NULL, check_at = NULL, updated_at = ?
		WHERE id = ? AND status = 'waiting' AND target = ? AND not_before IS ? AND resets_at IS ? AND updated_at = ?`,
		s.now(), run.ID, string(run.Target), run.NotBefore, run.ResetsAt, run.UpdatedAt))
}
