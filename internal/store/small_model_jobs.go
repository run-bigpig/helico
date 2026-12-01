package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
)

func (s *Store) BeginSmallModelJob(ctx context.Context, id string, conversation *string, job, prices json.RawMessage) error {
	hash := sha256.Sum256(prices)
	version := hex.EncodeToString(hash[:])
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO small_model_price_versions(id,data) VALUES (?,?)", version, string(prices)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO small_model_jobs(id,conversation_id,data,price_version) VALUES (?,?,?,?)",
			id, conversation, string(job), version)
		return err
	})
}

func (s *Store) OpenSmallModelJob(ctx context.Context, id string) (job, prices json.RawMessage, err error) {
	var data, catalog string
	err = s.db.QueryRowContext(ctx, `SELECT jobs.data, COALESCE(prices.data, json_extract(jobs.data,'$.prices'), '[]')
		FROM small_model_jobs jobs LEFT JOIN small_model_price_versions prices ON prices.id = jobs.price_version
		WHERE jobs.id = ? AND jobs.ended_at IS NULL`, id).Scan(&data, &catalog)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	return json.RawMessage(data), json.RawMessage(catalog), err
}

func (s *Store) FinishSmallModelJob(ctx context.Context, id string, ended int64, job, summary json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, "UPDATE small_model_jobs SET ended_at = ?, data = CASE WHEN price_version IS NULL AND json_type(data,'$.prices') = 'array' THEN json_set(?,'$.prices',json_extract(data,'$.prices')) ELSE ? END, stats_data = ? WHERE id = ? AND ended_at IS NULL",
		ended, string(job), string(job), string(summary), id)
	return err
}

func (s *Store) OpenSmallModelJobs(ctx context.Context) ([]json.RawMessage, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT data FROM small_model_jobs WHERE ended_at IS NULL ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	return readJSONRows[json.RawMessage](rows)
}

func (s *Store) SmallModelJobSummaries(ctx context.Context, since int64) ([]json.RawMessage, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT COALESCE(stats_data,data) FROM small_model_jobs WHERE ended_at >= ? ORDER BY ended_at,rowid", since)
	if err != nil {
		return nil, err
	}
	return readJSONRows[json.RawMessage](rows)
}

func (s *Store) SmallModelJobCosts(ctx context.Context, keys []string) (map[string]json.RawMessage, error) {
	ids, err := json.Marshal(keys)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, json_extract(data,'$.cost') FROM small_model_jobs
		WHERE id IN (SELECT value FROM json_each(?)) AND ended_at IS NOT NULL AND json_type(data,'$.cost') = 'object'`, string(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	costs := make(map[string]json.RawMessage)
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		costs[id] = json.RawMessage(raw)
	}
	return costs, rows.Err()
}

func (s *Store) OpenConversationHelperJobs(ctx context.Context, conversation string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM small_model_jobs
		WHERE conversation_id = ? AND ended_at IS NULL AND json_extract(data,'$.kind') = 'helper' ORDER BY rowid`, conversation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		jobs = append(jobs, id)
	}
	return jobs, rows.Err()
}
