package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"helico/internal/protocol"
)

type SessionImport struct {
	Agent, SessionID, ConversationID  string
	ImportedThrough, SourceModifiedAt int64
}

type ImportedItem struct {
	Key         string  `json:"key"`
	StageID     *string `json:"stageId"`
	Fingerprint string  `json:"fingerprint"`
}

type ImportedStage struct {
	ID       string
	Items    json.RawMessage
	Messages []ChatMessage
	Existing bool
}

func (s *Store) SessionImportForConversation(ctx context.Context, conversationID, agent string) (SessionImport, error) {
	record := SessionImport{Agent: agent, ConversationID: conversationID}
	err := s.db.QueryRowContext(ctx, `SELECT provider_session_id, imported_through, source_modified_at
		FROM session_imports WHERE conversation_id = ? AND agent = ?`, conversationID, agent).
		Scan(&record.SessionID, &record.ImportedThrough, &record.SourceModifiedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return SessionImport{}, nil
	}
	return record, err
}

func (s *Store) SessionImports(ctx context.Context, agent string) (map[string]SessionImport, map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT provider_session_id, conversation_id, imported_through, source_modified_at
		FROM session_imports WHERE agent = ?`, agent)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	imports := map[string]SessionImport{}
	for rows.Next() {
		record := SessionImport{Agent: agent}
		if err := rows.Scan(&record.SessionID, &record.ConversationID, &record.ImportedThrough, &record.SourceModifiedAt); err != nil {
			return nil, nil, err
		}
		imports[record.SessionID] = record
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows, err = s.db.QueryContext(ctx, `SELECT DISTINCT provider_session_id FROM conversation_stages
		WHERE agent = ? AND provider_session_id IS NOT NULL`, agent)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	owned := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, nil, err
		}
		owned[id] = true
	}
	return imports, owned, rows.Err()
}

func (s *Store) ImportedItems(ctx context.Context, record SessionImport) (map[string]ImportedItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT item_key, stage_id, fingerprint FROM session_import_items
		WHERE agent = ? AND session_id = ?`, record.Agent, record.SessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := map[string]ImportedItem{}
	for rows.Next() {
		var item ImportedItem
		if err := rows.Scan(&item.Key, &item.StageID, &item.Fingerprint); err != nil {
			return nil, err
		}
		items[item.Key] = item
	}
	return items, rows.Err()
}

func (s *Store) ImportedChat(ctx context.Context, stage string) (json.RawMessage, error) {
	var items string
	err := s.db.QueryRowContext(ctx, "SELECT items FROM helico_imported_chat WHERE stage_id = ?", stage).Scan(&items)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return json.RawMessage(items), err
}

func (s *Store) ImportObservation(ctx context.Context, id string) ([]ImportedItem, error) {
	var data string
	err := s.db.QueryRowContext(ctx, "SELECT before_items FROM session_import_observations WHERE conversation_id = ?", id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var items []ImportedItem
	err = json.Unmarshal([]byte(data), &items)
	return items, err
}

func (s *Store) SaveImportObservation(ctx context.Context, record SessionImport, items []ImportedItem) error {
	data, err := json.Marshal(items)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO session_import_observations (conversation_id, agent, session_id, before_items)
		VALUES (?, ?, ?, ?) ON CONFLICT(conversation_id) DO UPDATE SET agent = excluded.agent, session_id = excluded.session_id,
		before_items = excluded.before_items`, record.ConversationID, record.Agent, record.SessionID, string(data))
	return err
}

func (s *Store) CompleteImportObservation(ctx context.Context, record SessionImport, items []ImportedItem) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE session_imports SET source_modified_at = ?
			WHERE agent = ? AND provider_session_id = ? AND conversation_id = ?`,
			record.SourceModifiedAt, record.Agent, record.SessionID, record.ConversationID); err != nil {
			return err
		}
		if err := putImportedItems(ctx, tx, record, items); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM session_import_observations WHERE conversation_id = ?", record.ConversationID)
		return err
	})
}

func putImportedItems(ctx context.Context, tx *sql.Tx, record SessionImport, items []ImportedItem) error {
	if len(items) == 0 {
		return nil
	}
	write, err := tx.PrepareContext(ctx, `INSERT INTO session_import_items
		(agent, session_id, item_key, conversation_id, stage_id, fingerprint)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(agent, session_id, item_key) DO UPDATE SET fingerprint = excluded.fingerprint`)
	if err != nil {
		return err
	}
	defer write.Close()
	for _, item := range items {
		if _, err := write.ExecContext(ctx, record.Agent, record.SessionID, item.Key, record.ConversationID, item.StageID, item.Fingerprint); err != nil {
			return err
		}
	}
	return nil
}

// Commit the conversation, its display snapshots and the import cursor together.
func (s *Store) ImportSession(ctx context.Context, record SessionImport, created *ChatLaunch, nativeSession string, stages []ImportedStage, items []ImportedItem) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		if created != nil {
			projects, err := json.Marshal(created.Projects)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO conversations (id, title, title_locked, agent, workspace_path,
				managed_workspace, created_at, updated_at, project_paths, reference_paths) VALUES (?, ?, ?, ?, ?, 0, ?, ?, ?, '[]')`,
				record.ConversationID, created.Title, created.TitleLocked, record.Agent, created.CWD, now, now, string(projects)); err != nil {
				return err
			}
		} else {
			var running bool
			if err := tx.QueryRowContext(ctx, "SELECT session_id IS NOT NULL FROM conversations WHERE id = ?", record.ConversationID).Scan(&running); err != nil {
				return err
			}
			if running {
				return protocol.Reject("conversation-running", "conversation-running")
			}
		}
		for _, stage := range stages {
			if stage.Existing {
				var imported bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_stages
					WHERE id = ? AND conversation_id = ? AND ended_at IS NOT NULL AND session_id IS NULL)`, stage.ID, record.ConversationID).Scan(&imported); err != nil {
					return err
				}
				if !imported {
					return protocol.Reject("stage-not-found", "imported stage is no longer available")
				}
			} else {
				if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_stages
					(id, conversation_id, agent, provider_session_id, started_at, ended_at, received_sequence)
					VALUES (?, ?, ?, NULLIF(?, ''), ?, ?, (SELECT COALESCE(MAX(sequence), 0) FROM conversation_messages WHERE conversation_id = ?))`,
					stage.ID, record.ConversationID, record.Agent, nativeSession, now, now, record.ConversationID); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO helico_imported_chat (stage_id, items) VALUES (?, ?)
				ON CONFLICT(stage_id) DO UPDATE SET items = excluded.items`, stage.ID, string(stage.Items)); err != nil {
				return err
			}
			for _, message := range stage.Messages {
				if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_messages
					(conversation_id, stage_id, role, agent, text, event_key, complete, created_at)
					VALUES (?, ?, ?, ?, ?, ?, 1, ?) ON CONFLICT(stage_id, event_key) DO UPDATE SET text = excluded.text`,
					record.ConversationID, stage.ID, message.Role, record.Agent, message.Text, message.EventKey, message.CreatedAt); err != nil {
					return err
				}
			}
		}
		if len(stages) != 0 && created == nil {
			if _, err := tx.ExecContext(ctx, "UPDATE conversations SET updated_at = ? WHERE id = ?", now, record.ConversationID); err != nil {
				return err
			}
		}
		saved, err := tx.ExecContext(ctx, `INSERT INTO session_imports
			(agent, provider_session_id, conversation_id, imported_through, source_modified_at)
			VALUES (?, ?, ?, ?, ?) ON CONFLICT(agent, provider_session_id) DO UPDATE SET
			imported_through = excluded.imported_through, source_modified_at = excluded.source_modified_at
			WHERE session_imports.conversation_id = excluded.conversation_id`,
			record.Agent, record.SessionID, record.ConversationID, record.ImportedThrough, record.SourceModifiedAt)
		if err != nil {
			return err
		}
		rows, err := saved.RowsAffected()
		if err != nil {
			return err
		}
		if rows != 1 {
			return protocol.Reject("conversation-running", "the session was imported by another request")
		}
		return putImportedItems(ctx, tx, record, items)
	})
}
