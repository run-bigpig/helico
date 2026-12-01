package store

import (
	"context"
	"database/sql"
	"errors"

	"helico/internal/protocol"
)

const terminalSelect = `SELECT id, session_id, cwd, title, created_at, conversation_id, command, exited, exit_code, purpose FROM terminals`

func (s *Store) Terminals(ctx context.Context) ([]protocol.Terminal, error) {
	rows, err := s.db.QueryContext(ctx, terminalSelect+" ORDER BY created_at")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	terminals := []protocol.Terminal{}
	for rows.Next() {
		var terminal protocol.Terminal
		if err := rows.Scan(&terminal.ID, &terminal.SessionID, &terminal.Cwd, &terminal.Title, &terminal.CreatedAt,
			&terminal.ConversationID, &terminal.Command, &terminal.Exited, &terminal.ExitCode, &terminal.Purpose); err != nil {
			return nil, err
		}
		terminals = append(terminals, terminal)
	}
	return terminals, rows.Err()
}

func (s *Store) TerminalSession(ctx context.Context, id string) (string, error) {
	var sessionID string
	err := s.db.QueryRowContext(ctx, "SELECT session_id FROM terminals WHERE id = ?", id).Scan(&sessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return sessionID, err
}

func (s *Store) OwnsTerminalSession(ctx context.Context, sessionID string) (bool, error) {
	var owned bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM terminals WHERE session_id = ?)", sessionID).Scan(&owned)
	return owned, err
}

func (s *Store) CreateTerminal(ctx context.Context, terminal protocol.Terminal) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO terminals (id, session_id, cwd, title, created_at, conversation_id, command, purpose)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, terminal.ID, terminal.SessionID, terminal.Cwd, terminal.Title, terminal.CreatedAt,
		terminal.ConversationID, terminal.Command, terminal.Purpose)
	return err
}

func (s *Store) TerminalExit(ctx context.Context, sessionID string) (exited bool, code *int, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT exited, exit_code FROM terminals WHERE session_id = ?", sessionID).
		Scan(&exited, &code)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil, nil
	}
	return
}

func (s *Store) RemoveTerminal(ctx context.Context, sessionID string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM terminals WHERE session_id = ?", sessionID)
	return err
}

func (s *Store) FinishTerminal(ctx context.Context, sessionID string, code *int) (changed, release bool, err error) {
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		removed, err := tx.ExecContext(ctx, "DELETE FROM terminals WHERE session_id = ? AND command IS NULL", sessionID)
		if err != nil {
			return err
		}
		deleted, err := removed.RowsAffected()
		if err != nil {
			return err
		}
		if deleted > 0 {
			changed, release = true, true
			return nil
		}
		updated, err := tx.ExecContext(ctx, "UPDATE terminals SET exited = 1, exit_code = ? WHERE session_id = ? AND exited = 0", code, sessionID)
		if err != nil {
			return err
		}
		count, err := updated.RowsAffected()
		changed = count > 0
		return err
	})
	return changed, release, err
}
