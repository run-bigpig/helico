package store

import (
	"context"
	"encoding/json"
)

func (s *Store) DelegationDelivery(ctx context.Context, parent string) (json.RawMessage, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT data FROM delegation_deliveries
		WHERE parent_id = ? AND sent = 0 ORDER BY rowid LIMIT 1`, parent).Scan(&raw)
	return json.RawMessage(raw), err
}

func (s *Store) SaveDelegationDelivery(ctx context.Context, id, parent string, data json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO delegation_deliveries(id, parent_id, data, sent) VALUES (?, ?, ?, 0)
		ON CONFLICT(id) DO UPDATE SET data=excluded.data`, id, parent, string(data))
	return err
}

func (s *Store) DeleteDelegationDelivery(ctx context.Context, parent string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM delegation_deliveries WHERE parent_id = ?", parent)
	return err
}

func (s *Store) DeleteDelegationDeliveryByID(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM delegation_deliveries WHERE id = ?", id)
	return err
}
