package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

const pluginToolTable = `CREATE TABLE IF NOT EXISTS plugin_tool_writes (
	operation_id TEXT PRIMARY KEY,
	target_hash TEXT NOT NULL,
	status TEXT NOT NULL,
	result TEXT,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS plugin_tool_writes_target ON plugin_tool_writes(target_hash)
	WHERE status IN ('sending', 'unknown');`

type PluginToolWrite struct {
	Status string
	Result json.RawMessage
}

func (s *Store) PluginToolWrite(ctx context.Context, operationID, targetHash string) (PluginToolWrite, error) {
	return loadPluginToolWrite(ctx, s.db, operationID, targetHash)
}

type pluginToolQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func loadPluginToolWrite(ctx context.Context, q pluginToolQuery, operationID, targetHash string) (PluginToolWrite, error) {
	var write PluginToolWrite
	var result sql.NullString
	err := q.QueryRowContext(ctx, `SELECT status, result FROM plugin_tool_writes
		WHERE operation_id = ? OR (target_hash = ? AND status IN ('sending', 'unknown'))
		ORDER BY operation_id = ? DESC LIMIT 1`, operationID, targetHash, operationID).Scan(&write.Status, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return write, nil
	}
	write.Result = json.RawMessage(result.String)
	return write, err
}

// ClaimPluginToolWrite serializes retries through the same transaction that claims the write.
func (s *Store) ClaimPluginToolWrite(ctx context.Context, operationID, targetHash string) (PluginToolWrite, error) {
	var write PluginToolWrite
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		var err error
		write, err = loadPluginToolWrite(ctx, tx, operationID, targetHash)
		if err != nil || write.Status != "" {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO plugin_tool_writes (operation_id, target_hash, status, created_at)
			VALUES (?, ?, 'sending', ?)`, operationID, targetHash, s.now())
		return err
	})
	return write, err
}

func (s *Store) FinishPluginToolWrite(ctx context.Context, operationID, status string, result json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `UPDATE plugin_tool_writes SET status = ?, result = ?
		WHERE operation_id = ? AND status = 'sending'`, status, string(result), operationID)
	return err
}

func (s *Store) RecoverPluginToolWrites(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE plugin_tool_writes SET status = 'unknown' WHERE status = 'sending'`)
	return err
}
