package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

type UsageQuotaSample struct {
	At       int64   `json:"at"`
	Used     float64 `json:"used"`
	Reset    *int64  `json:"reset"`
	Identity *string `json:"identity"`
}

func (s *Store) ObserveQuotaSamples(ctx context.Context, samples map[string]UsageQuotaSample, cutoff int64) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		for scope, sample := range samples {
			var raw string
			err := tx.QueryRowContext(ctx, "SELECT data FROM usage_quota_samples WHERE scope = ? ORDER BY at DESC LIMIT 1", scope).Scan(&raw)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			var prior UsageQuotaSample
			if raw != "" && json.Unmarshal([]byte(raw), &prior) == nil {
				if prior.At > sample.At {
					continue
				}
				if !equalQuotaValue(prior.Identity, sample.Identity) || !equalQuotaValue(prior.Reset, sample.Reset) || prior.Used > sample.Used {
					if _, err := tx.ExecContext(ctx, "DELETE FROM usage_quota_samples WHERE scope = ?", scope); err != nil {
						return err
					}
				}
			}
			data, err := json.Marshal(sample)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO usage_quota_samples(scope,at,data) VALUES (?,?,?)
				ON CONFLICT(scope,at) DO UPDATE SET data=excluded.data`, scope, sample.At, string(data)); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM usage_quota_samples WHERE at < ?", cutoff)
		return err
	})
}

func equalQuotaValue[T comparable](left, right *T) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func (s *Store) UsageQuotaSamples(ctx context.Context, scope string, from, through int64) ([]UsageQuotaSample, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT data FROM usage_quota_samples WHERE scope = ? AND at >= ? AND at <= ? ORDER BY at",
		scope, from, through)
	if err != nil {
		return nil, err
	}
	return readJSONRows[UsageQuotaSample](rows)
}
