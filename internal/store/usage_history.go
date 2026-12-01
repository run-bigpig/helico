package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

type UsageModelTokens struct {
	Model         *string  `json:"model"`
	Input         int64    `json:"input"`
	Output        int64    `json:"output"`
	CacheRead     *int64   `json:"cacheRead"`
	CacheWrite    *int64   `json:"cacheWrite"`
	CacheWrite1h  *int64   `json:"cacheWrite1h"`
	CostUSD       *float64 `json:"costUsd"`
	RequestInputs []int64  `json:"requestInputs,omitempty"`
}

type UsageEvent struct {
	UsageModelTokens
	ID        string  `json:"id"`
	Agent     string  `json:"agent"`
	Account   *string `json:"account"`
	Identity  *string `json:"identity"`
	At        int64   `json:"at"`
	Session   *string `json:"session"`
	Turn      *string `json:"turn"`
	CWD       *string `json:"cwd"`
	Source    string  `json:"source"`
	Origin    string  `json:"origin"`
	CostKind  *string `json:"costKind"`
	Precision string  `json:"precision"`
	StartedAt *int64  `json:"startedAt,omitempty"`
}

func (s *Store) UsageEvents(ctx context.Context, since int64) ([]UsageEvent, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT data FROM usage_records WHERE at >= ? ORDER BY file,id", since)
	if err != nil {
		return nil, err
	}
	return readJSONRows[UsageEvent](rows)
}

func (s *Store) UsageCheckpoint(ctx context.Context, file string) (json.RawMessage, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, "SELECT data FROM usage_scan_files WHERE file = ?", file).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return json.RawMessage(raw), err
}

func (s *Store) SaveUsageFile(ctx context.Context, file string, events []UsageEvent, reset bool, checkpoint json.RawMessage) error {
	return s.saveUsageFile(ctx, file, events, reset, checkpoint, false)
}

func (s *Store) BackfillUsageFile(ctx context.Context, file string, events []UsageEvent) error {
	return s.saveUsageFile(ctx, file, events, false, nil, true)
}

func (s *Store) saveUsageFile(ctx context.Context, file string, events []UsageEvent, reset bool, checkpoint json.RawMessage, onlyMissing bool) error {
	if len(events) == 0 && !reset && checkpoint == nil {
		return nil
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if onlyMissing {
			var known bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM usage_records WHERE file = ?)", file).Scan(&known); err != nil || known {
				return err
			}
		}
		if reset {
			if _, err := tx.ExecContext(ctx, "DELETE FROM usage_records WHERE file = ?", file); err != nil {
				return err
			}
		}
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO usage_records(file,id,at,data) VALUES (?,?,?,?)
			ON CONFLICT(file,id) DO UPDATE SET at=excluded.at,data=excluded.data`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, event := range events {
			raw, err := json.Marshal(event)
			if err != nil {
				return err
			}
			if _, err := stmt.ExecContext(ctx, file, event.Agent+"/"+event.ID, event.At, string(raw)); err != nil {
				return err
			}
		}
		if checkpoint != nil {
			_, err = tx.ExecContext(ctx, `INSERT INTO usage_scan_files(file,data) VALUES (?,?)
				ON CONFLICT(file) DO UPDATE SET data=excluded.data`, file, string(checkpoint))
		}
		return err
	})
}

func (s *Store) UsageStageIdentity(ctx context.Context, stage string, liveIdentity *string) (*string, error) {
	var value *string
	err := s.db.QueryRowContext(ctx, "SELECT identity FROM usage_stage_identities WHERE stage = ?", stage).Scan(&value)
	if !errors.Is(err, sql.ErrNoRows) {
		return value, err
	}
	_, err = s.db.ExecContext(ctx, "INSERT OR IGNORE INTO usage_stage_identities(stage,identity) VALUES (?,?)", stage, liveIdentity)
	if err != nil {
		return nil, err
	}
	err = s.db.QueryRowContext(ctx, "SELECT identity FROM usage_stage_identities WHERE stage = ?", stage).Scan(&value)
	return value, err
}

func (s *Store) UsageTranscriptStages(ctx context.Context, session string) ([]ConversationStage, error) {
	return s.stages(ctx, " WHERE provider_session_id = ? ORDER BY started_at, rowid", session)
}

func (s *Store) UnrebuiltUsageStages(ctx context.Context) ([]ConversationStage, error) {
	return s.stages(ctx, ` WHERE ended_at IS NOT NULL AND NOT EXISTS
		(SELECT 1 FROM usage_rebuilt_stages WHERE stage = conversation_stages.id) ORDER BY started_at, rowid`)
}

func (s *Store) MarkUsageStageRebuilt(ctx context.Context, stage string) error {
	_, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO usage_rebuilt_stages(stage) VALUES (?)", stage)
	return err
}

type UsageSmallModelJob struct {
	Data      json.RawMessage
	HasPrices bool
}

func (s *Store) UnrebuiltUsageSmallModelJobs(ctx context.Context) ([]UsageSmallModelJob, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT jobs.data, json_array_length(COALESCE(
		prices.data, json_extract(jobs.data,'$.prices'), '[]')) > 0
		FROM small_model_jobs jobs LEFT JOIN small_model_price_versions prices ON prices.id = jobs.price_version
		WHERE jobs.ended_at IS NOT NULL AND json_extract(jobs.data,'$.kind') != 'helper'
		AND json_type(jobs.data,'$.metering') = 'object'
		AND NOT EXISTS (SELECT 1 FROM usage_records WHERE file = 'quick:' || jobs.id)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := []UsageSmallModelJob{}
	for rows.Next() {
		var raw string
		var job UsageSmallModelJob
		if err := rows.Scan(&raw, &job.HasPrices); err != nil {
			return nil, err
		}
		job.Data = json.RawMessage(raw)
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}
