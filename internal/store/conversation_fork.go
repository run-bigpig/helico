package store

import (
	"context"
	"database/sql"
)

type ForkedStage struct {
	ConversationStage
	Messages []ChatMessage
}

// CreateConversationFork commits the conversation and its finished history together.
func (s *Store) CreateConversationFork(ctx context.Context, id, agent string, source Conversation, stages []ForkedStage) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		if _, err := tx.ExecContext(ctx, `INSERT INTO conversations
			(id, agent, title, title_locked, workspace_path, managed_workspace, project_paths, reference_paths,
			 project_starts, chat_options, created_at, updated_at, workspace_read_only, model_provider, forked_from_id)
			VALUES (?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, agent, source.Title+" · 分支",
			source.WorkspacePath, source.ManagedWorkspace, string(source.ProjectPaths), string(source.ReferencePaths),
			string(source.ProjectStarts), string(source.StoredChatOptions), now, now, source.WorkspaceReadOnly,
			source.ModelProvider, source.ID); err != nil {
			return err
		}
		var sequence int64
		for _, stage := range stages {
			if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_stages
				(id, conversation_id, agent, started_at, ended_at, plan_only, provider_route, account, received_sequence)
				VALUES (?, ?, ?, ?, ?, ?, NULLIF(?, 'null'), ?, ?)`, stage.ID, id, stage.Agent,
				stage.StartedAt, stage.EndedAt, stage.PlanOnly, string(stage.ProviderRoute), stage.Account, sequence); err != nil {
				return err
			}
			for _, message := range stage.Messages {
				result, err := tx.ExecContext(ctx, `INSERT INTO conversation_messages
					(conversation_id, stage_id, role, agent, text, event_key, complete, created_at)
					VALUES (?, ?, ?, ?, ?, ?, 1, ?)`, id, stage.ID, message.Role, message.Agent, message.Text,
					message.EventKey, message.CreatedAt)
				if err != nil {
					return err
				}
				sequence, err = result.LastInsertId()
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
}
