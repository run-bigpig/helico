package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"

	"helico/internal/protocol"
)

type TerminalCommand struct {
	ID          string  `json:"id"`
	Label       string  `json:"label"`
	Command     string  `json:"command"`
	Run         bool    `json:"run"`
	ProjectPath *string `json:"projectPath"`
	CreatedAt   int64   `json:"createdAt"`
}

type ChatCommand struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Prompt      string  `json:"prompt"`
	ProjectPath *string `json:"projectPath"`
	CreatedAt   int64   `json:"createdAt"`
	PinnedAt    *int64  `json:"pinnedAt"`
}

const terminalCommandColumns = "id, label, command, run, project_path, created_at"
const chatCommandColumns = "id, name, description, prompt, project_path, created_at, pinned_at"

func scanTerminalCommand(row interface{ Scan(...any) error }) (TerminalCommand, error) {
	var item TerminalCommand
	var run int
	err := row.Scan(&item.ID, &item.Label, &item.Command, &run, &item.ProjectPath, &item.CreatedAt)
	item.Run = run == 1
	return item, err
}

func scanChatCommand(row interface{ Scan(...any) error }) (ChatCommand, error) {
	var item ChatCommand
	err := row.Scan(&item.ID, &item.Name, &item.Description, &item.Prompt, &item.ProjectPath, &item.CreatedAt, &item.PinnedAt)
	return item, err
}

func (s *Store) TerminalCommands(ctx context.Context) ([]TerminalCommand, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+terminalCommandColumns+" FROM terminal_commands ORDER BY created_at, rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []TerminalCommand{}
	for rows.Next() {
		item, err := scanTerminalCommand(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) ChatCommands(ctx context.Context) ([]ChatCommand, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+chatCommandColumns+" FROM chat_commands ORDER BY created_at, rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ChatCommand{}
	for rows.Next() {
		item, err := scanChatCommand(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) SaveTerminalCommand(ctx context.Context, item TerminalCommand) (TerminalCommand, error) {
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		if item.ID == "" {
			var count int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM terminal_commands").Scan(&count); err != nil {
				return err
			}
			if count >= 200 {
				return protocol.Reject("terminal_commands_full", "最多保存 200 条常用命令")
			}
			item.ID, item.CreatedAt = uuid.NewString(), s.now()
			_, err := tx.ExecContext(ctx, "INSERT INTO terminal_commands ("+terminalCommandColumns+") VALUES (?, ?, ?, ?, ?, ?)",
				item.ID, item.Label, item.Command, item.Run, item.ProjectPath, item.CreatedAt)
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE terminal_commands SET label = ?, command = ?, run = ?, project_path = ? WHERE id = ?",
			item.Label, item.Command, item.Run, item.ProjectPath, item.ID); err != nil {
			return err
		}
		var err error
		item, err = scanTerminalCommand(tx.QueryRowContext(ctx, "SELECT "+terminalCommandColumns+" FROM terminal_commands WHERE id = ?", item.ID))
		if errors.Is(err, sql.ErrNoRows) {
			return protocol.Reject("terminal_command_not_found", "这条常用命令已经被删除了")
		}
		return err
	})
	return item, err
}

func (s *Store) SaveChatCommand(ctx context.Context, item ChatCommand) (ChatCommand, error) {
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		var taken bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM chat_commands
			WHERE lower(name) = lower(?) AND project_path IS ? AND id <> ?)`, item.Name, item.ProjectPath, item.ID).Scan(&taken)
		if err != nil {
			return err
		}
		if taken {
			prefix := "已经有 /"
			if item.ProjectPath != nil {
				prefix = "这个项目已经有 /"
			}
			return protocol.Reject("chat_command_taken", prefix+item.Name+" 了")
		}
		if item.ID == "" {
			var count int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM chat_commands").Scan(&count); err != nil {
				return err
			}
			if count >= 200 {
				return protocol.Reject("chat_commands_full", "最多保存 200 条命令")
			}
			item.ID, item.CreatedAt, item.PinnedAt = uuid.NewString(), s.now(), nil
			_, err := tx.ExecContext(ctx, `INSERT INTO chat_commands (id, name, description, prompt, project_path, created_at)
				VALUES (?, ?, ?, ?, ?, ?)`, item.ID, item.Name, item.Description, item.Prompt, item.ProjectPath, item.CreatedAt)
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE chat_commands SET name = ?, description = ?, prompt = ?, project_path = ? WHERE id = ?",
			item.Name, item.Description, item.Prompt, item.ProjectPath, item.ID); err != nil {
			return err
		}
		item, err = chatCommandByID(ctx, tx, item.ID)
		return err
	})
	return item, err
}

func chatCommandByID(ctx context.Context, tx *sql.Tx, id string) (ChatCommand, error) {
	item, err := scanChatCommand(tx.QueryRowContext(ctx, "SELECT "+chatCommandColumns+" FROM chat_commands WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return item, protocol.Reject("chat_command_not_found", "这条命令已经被删除了")
	}
	return item, err
}

func (s *Store) PinChatCommand(ctx context.Context, id string, pinned bool) (ChatCommand, bool, error) {
	var item ChatCommand
	changed := false
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		var err error
		item, err = chatCommandByID(ctx, tx, id)
		if err != nil || pinned == (item.PinnedAt != nil) {
			return err
		}
		if pinned {
			var count int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM chat_commands WHERE pinned_at IS NOT NULL").Scan(&count); err != nil {
				return err
			}
			if count >= 3 {
				return protocol.Reject("chat_command_pins_full", "最多固定 3 条命令，先取消一条")
			}
			item.PinnedAt = new(s.now())
		} else {
			item.PinnedAt = nil
		}
		changed, err = changedRows(tx.ExecContext(ctx, "UPDATE chat_commands SET pinned_at = ? WHERE id = ?", item.PinnedAt, id))
		return err
	})
	return item, changed, err
}

func (s *Store) DeleteTerminalCommand(ctx context.Context, id string) (bool, error) {
	return changedRows(s.db.ExecContext(ctx, "DELETE FROM terminal_commands WHERE id = ?", id))
}

func (s *Store) DeleteChatCommand(ctx context.Context, id string) (bool, error) {
	return changedRows(s.db.ExecContext(ctx, "DELETE FROM chat_commands WHERE id = ?", id))
}
