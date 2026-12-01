package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"helico/internal/protocol"
)

type ConversationStage struct {
	ID                string          `json:"id"`
	ConversationID    string          `json:"conversationId"`
	Agent             string          `json:"agent"`
	ProviderSessionID *string         `json:"providerSessionId"`
	SessionID         *string         `json:"sessionId"`
	ReceivedSequence  int64           `json:"receivedSequence"`
	StartedAt         int64           `json:"startedAt"`
	EndedAt           *int64          `json:"endedAt"`
	ExitCode          *int            `json:"exitCode"`
	PlanOnly          bool            `json:"planOnly"`
	ProviderRoute     json.RawMessage `json:"route"`
	Account           *string         `json:"account"`
}

const stageSelect = `SELECT id, conversation_id, agent, provider_session_id, session_id,
	received_sequence, started_at, ended_at, exit_code, plan_only, provider_route, account
	FROM conversation_stages`

func (s *Store) stages(ctx context.Context, where string, args ...any) ([]ConversationStage, error) {
	rows, err := s.db.QueryContext(ctx, stageSelect+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConversationStage{}
	for rows.Next() {
		var stage ConversationStage
		var route sql.NullString
		if err := rows.Scan(&stage.ID, &stage.ConversationID, &stage.Agent, &stage.ProviderSessionID, &stage.SessionID,
			&stage.ReceivedSequence, &stage.StartedAt, &stage.EndedAt, &stage.ExitCode, &stage.PlanOnly, &route, &stage.Account); err != nil {
			return nil, err
		}
		stage.ProviderRoute = readJSON(route, "null", "{", "stage provider route")
		out = append(out, stage)
	}
	return out, rows.Err()
}

func (s *Store) Stages(ctx context.Context, conversationID string) ([]ConversationStage, error) {
	return s.stages(ctx, " WHERE conversation_id = ? ORDER BY started_at, rowid", conversationID)
}

func (s *Store) ActiveStages(ctx context.Context) ([]ConversationStage, error) {
	return s.stages(ctx, " WHERE ended_at IS NULL AND session_id IS NOT NULL ORDER BY started_at, rowid")
}

type ChatLaunch struct {
	ConversationID       string
	StageID              string
	TaskID               *string
	RoutineID            *string
	SquadRunID           *string
	SessionID            string
	Agent                string
	Title                string
	TitleLocked          bool
	Managed              bool
	CWD                  string
	Projects             []string
	References           []string
	Readable             []string
	PlanOnly             bool
	WorkspaceReadOnly    bool
	ChatOptions          json.RawMessage
	Channel              json.RawMessage
	Profile              json.RawMessage
	ModelProvider        *string
	ProviderRoute        json.RawMessage
	Account              *string
	ChannelInstructions  string
	Source               json.RawMessage
	AutoInvestigationID  *string
	HandoffFrom          string
	HelperOf             *string
	ParentConversationID *string
	AgentCallID          *string
}

// Attach the stage and its conversation together so core can recover the daemon session.
func (s *Store) AttachChatStage(ctx context.Context, launch ChatLaunch) error {
	projects, err := json.Marshal(launch.Projects)
	if err != nil {
		return err
	}
	references, err := json.Marshal(launch.References)
	if err != nil {
		return err
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		if launch.ChannelInstructions != "" {
			var exists bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM conversations WHERE id = ? AND channel IS NOT NULL)", launch.ConversationID).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return protocol.Reject("channel-not-found", "the channel conversation was removed")
			}
		}
		var result sql.Result
		var err error
		if launch.HandoffFrom != "" {
			// The new process can initialize with a stage while the old agent remains selected.
			result, err = tx.ExecContext(ctx, `UPDATE conversations SET session_id = ?, updated_at = ?
				WHERE id = ? AND task_id IS ? AND agent = ? AND session_id IS NULL AND archived_at IS NULL`,
				launch.SessionID, now, launch.ConversationID, launch.TaskID, launch.HandoffFrom)
		} else {
			var profile any
			if len(launch.Profile) != 0 && string(launch.Profile) != "null" {
				profile = string(launch.Profile)
			}
			result, err = tx.ExecContext(ctx, `INSERT INTO conversations (id, title, title_locked, agent, workspace_path,
				managed_workspace, session_id, created_at, updated_at, project_paths, reference_paths, task_id, chat_options, model_provider,
				workspace_read_only, agent_profile)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET title = CASE WHEN excluded.task_id IS NULL THEN conversations.title ELSE excluded.title END,
				agent = excluded.agent, workspace_path = excluded.workspace_path,
				session_id = excluded.session_id, updated_at = excluded.updated_at, project_paths = excluded.project_paths,
				reference_paths = excluded.reference_paths, chat_options = excluded.chat_options,
				workspace_read_only = CASE WHEN excluded.task_id IS NULL THEN conversations.workspace_read_only ELSE excluded.workspace_read_only END,
				agent_profile = COALESCE(excluded.agent_profile, conversations.agent_profile)
			WHERE conversations.task_id IS excluded.task_id AND conversations.session_id IS NULL AND conversations.archived_at IS NULL`,
				launch.ConversationID, launch.Title, launch.TitleLocked, launch.Agent, launch.CWD, launch.Managed, launch.SessionID, now, now,
				string(projects), string(references), launch.TaskID, string(launch.ChatOptions), launch.ModelProvider, launch.WorkspaceReadOnly, profile)
		}
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return protocol.Reject("conversation-running", "conversation-running")
		}
		var route *string
		if len(launch.ProviderRoute) != 0 && string(launch.ProviderRoute) != "null" {
			encoded := string(launch.ProviderRoute)
			route = &encoded
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO conversation_stages
			(id, conversation_id, agent, session_id, started_at, plan_only, received_sequence, provider_route, account)
			VALUES (?, ?, ?, ?, ?, ?, (SELECT COALESCE(MAX(sequence), 0) FROM conversation_messages WHERE conversation_id = ?), ?, ?)`,
			launch.StageID, launch.ConversationID, launch.Agent, launch.SessionID, now, launch.PlanOnly, launch.ConversationID, route, launch.Account)
		return err
	})
}

func (s *Store) CommitChatHandoff(ctx context.Context, launch ChatLaunch) error {
	projects, err := json.Marshal(launch.Projects)
	if err != nil {
		return err
	}
	references, err := json.Marshal(launch.References)
	if err != nil {
		return err
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		result, err := tx.ExecContext(ctx, `UPDATE conversations SET agent = ?, chat_options = ?,
			workspace_path = ?, project_paths = ?, reference_paths = ?, updated_at = ?
			WHERE id = ? AND session_id = ? AND agent = ? AND task_id IS ? AND archived_at IS NULL
			AND EXISTS(SELECT 1 FROM conversation_stages
				WHERE id = ? AND conversation_id = ? AND session_id = ? AND agent = ? AND ended_at IS NULL)`,
			launch.Agent, string(launch.ChatOptions), launch.CWD, string(projects), string(references), now,
			launch.ConversationID, launch.SessionID, launch.HandoffFrom, launch.TaskID,
			launch.StageID, launch.ConversationID, launch.SessionID, launch.Agent)
		if err != nil {
			return err
		}
		if count, err := result.RowsAffected(); err != nil || count != 1 {
			if err != nil {
				return err
			}
			return protocol.Reject("chat-not-running", "the prepared handoff no longer owns this conversation")
		}
		if launch.TaskID == nil {
			return nil
		}
		result, err = tx.ExecContext(ctx, `UPDATE tasks SET agent = ?, updated_at = ?,
			status = CASE WHEN status IN (?, ?) THEN ? ELSE status END,
			awaiting_input = 0 WHERE id = ? AND agent = ? AND squad_id IS NULL AND status != ?`,
			launch.Agent, now, protocol.Review, protocol.Done, protocol.Running, *launch.TaskID,
			launch.HandoffFrom, protocol.Abandoned)
		if err != nil {
			return err
		}
		if count, err := result.RowsAffected(); err != nil || count != 1 {
			if err != nil {
				return err
			}
			return protocol.Reject("run-in-progress", "the task changed during handoff")
		}
		return nil
	})
}

func (s *Store) UpdateStageReplay(ctx context.Context, stageID, threadID string, offset int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE conversation_stages
		SET provider_session_id = COALESCE(NULLIF(?, ''), provider_session_id), chat_offset = MAX(chat_offset, ?)
		WHERE id = ?`, threadID, offset, stageID)
	return err
}

func (s *Store) DiscardChatStage(ctx context.Context, conversationID, stageID, sessionID string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE conversations SET session_id = NULL
			WHERE id = ? AND session_id = ?`, conversationID, sessionID)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM conversation_stages
			WHERE id = ? AND conversation_id = ? AND session_id = ?`, stageID, conversationID, sessionID)
		return err
	})
}

func (s *Store) FinishChatStage(ctx context.Context, stageID, sessionID string, code *int) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		result, err := tx.ExecContext(ctx, `UPDATE conversation_stages SET ended_at = ?, exit_code = ?,
			received_sequence = (SELECT COALESCE(MAX(sequence), 0) FROM conversation_messages
				WHERE conversation_id = conversation_stages.conversation_id)
			WHERE id = ? AND session_id = ? AND ended_at IS NULL`, now, code, stageID, sessionID)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil || count == 0 {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE conversations SET session_id = NULL, updated_at = ?
			WHERE session_id = ? AND id = (SELECT conversation_id FROM conversation_stages WHERE id = ?)`,
			now, sessionID, stageID)
		return err
	})
}

func (s *Store) RecordChatMessage(ctx context.Context, stageID, role, key, text string, complete bool, at int64) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		var conversationID, agent string
		err := tx.QueryRowContext(ctx, "SELECT conversation_id, agent FROM conversation_stages WHERE id = ?", stageID).
			Scan(&conversationID, &agent)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO conversation_messages
			(conversation_id, stage_id, role, agent, text, event_key, complete, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(stage_id, event_key) DO UPDATE SET text = excluded.text, complete = excluded.complete
			WHERE conversation_messages.text != excluded.text OR conversation_messages.complete != excluded.complete`,
			conversationID, stageID, role, agent, text, key, complete, at)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil || count == 0 {
			return err
		}
		title := ""
		if role == "user" {
			line, _, _ := strings.Cut(text, "\n")
			runes := []rune(strings.Join(strings.Fields(line), " "))
			title = string(runes[:min(40, len(runes))])
		}
		_, err = tx.ExecContext(ctx, `UPDATE conversations SET updated_at = MAX(updated_at, ?),
			title = CASE WHEN title_locked = 0 AND title = '新会话' AND ? != '' THEN ? ELSE title END
			WHERE id = ?`, at, title, title, conversationID)
		return err
	})
}

type ChatMessage struct {
	Sequence       int64  `json:"sequence"`
	ConversationID string `json:"conversationId"`
	StageID        string `json:"stageId"`
	Role           string `json:"role"`
	Agent          string `json:"agent"`
	Text           string `json:"text"`
	EventKey       string `json:"eventKey"`
	Complete       bool   `json:"complete"`
	CreatedAt      int64  `json:"createdAt"`
}

func (s *Store) ChatHistory(ctx context.Context, conversationID string) ([]ChatMessage, error) {
	return s.chatHistory(ctx, "conversation_id = ?", conversationID)
}

func (s *Store) StageChatHistory(ctx context.Context, stageID string) ([]ChatMessage, error) {
	return s.chatHistory(ctx, "stage_id = ?", stageID)
}

func (s *Store) chatHistory(ctx context.Context, predicate, id string) ([]ChatMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sequence, conversation_id, stage_id, role, agent, text, event_key, complete, created_at
		FROM conversation_messages WHERE `+predicate+` ORDER BY sequence`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := []ChatMessage{}
	for rows.Next() {
		var message ChatMessage
		if err := rows.Scan(&message.Sequence, &message.ConversationID, &message.StageID, &message.Role, &message.Agent,
			&message.Text, &message.EventKey, &message.Complete, &message.CreatedAt); err != nil {
			return nil, err
		}
		messages = append(messages, message)
	}
	return messages, rows.Err()
}
