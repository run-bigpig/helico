package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"

	"helico/internal/protocol"
)

type DashboardRun struct {
	Agent              string
	Model, Outcome     *string
	StartedAt, EndedAt int64
	Tokens             *int64
}

type DashboardTurn struct {
	ID, ConversationID, Agent, State string
	Model                            *string
	Duration, Input, Output, Tokens  *int64
	UsageLimit                       bool
	EndedAt                          int64
}

func (s *Store) DashboardRuns(ctx context.Context, since int64) ([]DashboardRun, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT agent, model, outcome, started_at, ended_at, total_tokens
		FROM agent_runs WHERE ended_at >= ? ORDER BY started_at, rowid`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []DashboardRun{}
	for rows.Next() {
		var row DashboardRun
		if err := rows.Scan(&row.Agent, &row.Model, &row.Outcome, &row.StartedAt, &row.EndedAt, &row.Tokens); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func (s *Store) DashboardTurns(ctx context.Context, since int64) ([]DashboardTurn, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT item_id, conversation_id, agent, model, state, duration_ms,
		total_tokens, usage_limit, ended_at FROM chat_turns
		WHERE task_id IS NULL AND ended_at >= ? ORDER BY rowid`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []DashboardTurn{}
	for rows.Next() {
		var row DashboardTurn
		if err := rows.Scan(&row.ID, &row.ConversationID, &row.Agent, &row.Model, &row.State, &row.Duration,
			&row.Tokens, &row.UsageLimit, &row.EndedAt); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func (s *Store) RecordDashboardTurns(ctx context.Context, stage, conversation string, turns []DashboardTurn, limits []string) error {
	if len(turns) == 0 && len(limits) == 0 {
		return nil
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		var taskID *string
		if err := tx.QueryRowContext(ctx, "SELECT task_id FROM conversations WHERE id = ?", conversation).Scan(&taskID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		for _, turn := range turns {
			if _, err := tx.ExecContext(ctx, `INSERT INTO chat_turns
				(stage_id,item_id,conversation_id,task_id,agent,model,state,duration_ms,input_tokens,output_tokens,total_tokens,ended_at)
				VALUES (?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(stage_id,item_id) DO UPDATE SET
				state=excluded.state,duration_ms=COALESCE(excluded.duration_ms,chat_turns.duration_ms),
				input_tokens=COALESCE(excluded.input_tokens,chat_turns.input_tokens),
				output_tokens=COALESCE(excluded.output_tokens,chat_turns.output_tokens),
				total_tokens=COALESCE(excluded.total_tokens,chat_turns.total_tokens),model=COALESCE(excluded.model,chat_turns.model)`,
				stage, turn.ID, conversation, taskID, turn.Agent, turn.Model, turn.State,
				turn.Duration, turn.Input, turn.Output, turn.Tokens, turn.EndedAt); err != nil {
				return err
			}
		}
		for _, id := range limits {
			if _, err := tx.ExecContext(ctx, "UPDATE chat_turns SET usage_limit = 1 WHERE stage_id = ? AND item_id = ?", stage, id); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) UncountedDashboardStages(ctx context.Context) ([]ConversationStage, error) {
	return s.stages(ctx, ` WHERE ended_at IS NOT NULL AND NOT EXISTS
		(SELECT 1 FROM chat_turn_stages WHERE stage_id = conversation_stages.id) ORDER BY started_at, rowid`)
}

func (s *Store) MarkDashboardStageCounted(ctx context.Context, stage string) error {
	_, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO chat_turn_stages(stage_id,counted_at) VALUES (?,?)", stage, s.now())
	return err
}

func recordDashboardRunTransition(ctx context.Context, tx *sql.Tx, before protocol.TaskStatus, after protocol.Task, at int64) error {
	if before == after.Status {
		return nil
	}
	finished := before == protocol.Review || before == protocol.Done
	switch {
	case after.Status == protocol.Running:
		if after.Agent == nil {
			return nil
		}
		kind := "run"
		if finished {
			if err := judgeDashboardRun(ctx, tx, after.ID, "continued", at, false); err != nil {
				return err
			}
			kind = "continue"
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO agent_runs(id,task_id,kind,agent,started_at) VALUES (?,?,?,?,?)",
			uuid.NewString(), after.ID, kind, *after.Agent, at)
		return err
	case before == protocol.Running:
		endedBy := "submit"
		var outcome *string
		var outcomeAt *int64
		if after.Status != protocol.Review {
			endedBy, outcome, outcomeAt = "closed", new("closed"), &at
		}
		_, err := tx.ExecContext(ctx, `UPDATE agent_runs AS run SET ended_at=?,ended_by=?,outcome=?,outcome_at=?,
			(input_tokens,output_tokens,total_tokens,work_ms)=(SELECT SUM(input_tokens),SUM(output_tokens),
				SUM(total_tokens),SUM(duration_ms) FROM chat_turns WHERE task_id=run.task_id AND ended_at BETWEEN run.started_at AND ?),
			model=(SELECT model FROM chat_turns WHERE task_id=run.task_id AND ended_at BETWEEN run.started_at AND ?
				AND model IS NOT NULL ORDER BY ended_at DESC,rowid DESC LIMIT 1)
			WHERE id=(SELECT id FROM agent_runs WHERE task_id=? AND ended_at IS NULL ORDER BY started_at DESC,rowid DESC LIMIT 1)`,
			at, endedBy, outcome, outcomeAt, at, at, after.ID)
		return err
	case before == protocol.Review && after.Status == protocol.Done:
		return judgeDashboardRun(ctx, tx, after.ID, "accepted", at, false)
	case finished && after.Status == protocol.Pending:
		return judgeDashboardRun(ctx, tx, after.ID, "redone", at, true)
	}
	return nil
}

func judgeDashboardRun(ctx context.Context, tx *sql.Tx, task, outcome string, at int64, override bool) error {
	_, err := tx.ExecContext(ctx, `UPDATE agent_runs SET outcome=?,outcome_at=? WHERE
		id=(SELECT id FROM agent_runs WHERE task_id=? AND ended_at IS NOT NULL ORDER BY started_at DESC,rowid DESC LIMIT 1)
		AND (outcome IS NULL OR (? AND outcome!='closed'))`, outcome, at, task, override)
	return err
}
