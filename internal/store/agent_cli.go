package store

import (
	"context"
	"encoding/json"
)

func (s *Store) AgentCLIOperations(ctx context.Context) ([]json.RawMessage, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT data FROM agent_cli_operations")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []json.RawMessage
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		records = append(records, json.RawMessage(data))
	}
	return records, rows.Err()
}

func (s *Store) SaveAgentCLIOperation(ctx context.Context, agent string, data json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO agent_cli_operations (agent, data) VALUES (?, ?)
		ON CONFLICT(agent) DO UPDATE SET data = excluded.data`, agent, string(data))
	return err
}
