package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"helico/internal/protocol"
)

type ConversationFilter struct {
	IncludeTasks     bool `json:"includeTasks"`
	IncludeSquads    bool `json:"includeSquads"`
	IncludeDelegates bool `json:"includeDelegates"`
}

type Conversation struct {
	ID                   string                   `json:"id"`
	Title                string                   `json:"title"`
	TitleLocked          bool                     `json:"titleLocked"`
	Agent                string                   `json:"agent"`
	WorkspacePath        string                   `json:"workspacePath"`
	ProjectPaths         json.RawMessage          `json:"projectPaths"`
	ReferencePaths       json.RawMessage          `json:"referencePaths,omitempty"`
	ManagedWorkspace     bool                     `json:"managedWorkspace"`
	SessionID            *string                  `json:"sessionId"`
	CreatedAt            int64                    `json:"createdAt"`
	UpdatedAt            int64                    `json:"updatedAt"`
	Context              json.RawMessage          `json:"context"`
	LastExit             *conversationExit        `json:"lastExit"`
	TaskID               *string                  `json:"taskId"`
	PlanOnly             bool                     `json:"planOnly"`
	PinnedAt             *int64                   `json:"pinnedAt"`
	ArchivedAt           *int64                   `json:"archivedAt"`
	RoutineID            *string                  `json:"routineId"`
	ForkedFromID         *string                  `json:"forkedFromId"`
	DiscussionID         *string                  `json:"discussionId"`
	SquadRunID           *string                  `json:"squadRunId"`
	Profile              json.RawMessage          `json:"profile"`
	ParentConversationID *string                  `json:"parentConversationId"`
	AgentCallID          *string                  `json:"agentCallId"`
	HelperOf             *string                  `json:"helperOf"`
	WorkspaceReadOnly    bool                     `json:"workspaceReadOnly"`
	Source               json.RawMessage          `json:"source"`
	Preparing            *ConversationPreparation `json:"preparing,omitempty"`
	AutoInvestigationID  *string                  `json:"autoInvestigationId"`
	ModelProvider        *string                  `json:"modelProvider"`
	Route                *ConversationRoute       `json:"route"`
	AuthPending          bool                     `json:"authenticationPending,omitempty"`
	Channel              json.RawMessage          `json:"channel"`
	ChatOptions          ConversationChatOptions  `json:"chatOptions"`
	Chat                 *ConversationActivity    `json:"chat"`
	Delegation           *ConversationDelegation  `json:"delegation,omitempty"`
	Starting             bool                     `json:"starting"`
	AllowBypass          bool                     `json:"-"`
	StoredChatOptions    json.RawMessage          `json:"-"`
	AuthenticationAgent  string                   `json:"-"`
	ProjectStarts        json.RawMessage          `json:"-"`
}

type ConversationDelegation struct {
	Open     int  `json:"open"`
	Awaiting int  `json:"awaiting"`
	Writing  bool `json:"writing"`
}

type ConversationPreparation struct {
	Step   string  `json:"step"`
	Error  *string `json:"error"`
	Reason string  `json:"reason,omitempty"`
}

type ConversationActivity struct {
	Turn         string               `json:"turn"`
	Suggestion   string               `json:"suggestion,omitempty"`
	Request      *ConversationRequest `json:"request,omitempty"`
	BetweenTurns bool                 `json:"betweenTurns,omitempty"`
}

type ConversationRequest struct {
	ID        string   `json:"requestId"`
	Kind      string   `json:"kind"`
	Tool      *string  `json:"tool"`
	Title     string   `json:"title"`
	Decisions []string `json:"decisions"`
	Open      int      `json:"open"`
	Async     bool     `json:"async,omitempty"`
}

type conversationExit struct {
	Code *int  `json:"code"`
	At   int64 `json:"at"`
}

type ConversationChatOptions struct {
	PermissionMode *string `json:"permissionMode"`
	Model          *string `json:"model"`
	Effort         *string `json:"effort"`
	Account        *string `json:"account"`
}

type ConversationRoute struct {
	ProviderID string  `json:"providerId"`
	Name       *string `json:"name"`
	Reason     string  `json:"reason"`
}

const conversationSelect = `SELECT c.id, c.title, c.title_locked, c.agent, c.workspace_path,
	c.project_paths, c.reference_paths, c.managed_workspace, c.session_id, c.created_at, c.updated_at,
	(SELECT exit_code FROM conversation_stages WHERE conversation_id = c.id AND ended_at IS NOT NULL
	 ORDER BY started_at DESC, rowid DESC LIMIT 1),
	(SELECT ended_at FROM conversation_stages WHERE conversation_id = c.id AND ended_at IS NOT NULL
	 ORDER BY started_at DESC, rowid DESC LIMIT 1),
	COALESCE((SELECT plan_only FROM conversation_stages WHERE conversation_id = c.id
	 ORDER BY started_at DESC, rowid DESC LIMIT 1), 0),
	c.task_id, c.pinned_at, c.archived_at, c.routine_id, c.forked_from_id, c.discussion_id,
	c.squad_run_id, c.workspace_read_only, c.helper_of, c.source, c.agent_profile,
	c.parent_conversation_id, c.agent_call_id, c.model_provider, c.auto_investigation_id, c.channel, c.chat_options,
	(SELECT context_usage FROM conversation_stages WHERE conversation_id = c.id ORDER BY started_at DESC, rowid DESC LIMIT 1),
	c.project_starts,
	(SELECT CASE WHEN json_valid(provider_route) THEN json_extract(provider_route, '$.providerId') END
	 FROM conversation_stages WHERE conversation_id = c.id ORDER BY started_at DESC, rowid DESC LIMIT 1)
	FROM conversations AS c`

func readConversation(rows *sql.Rows) (Conversation, error) {
	var c Conversation
	var exitAt *int64
	var exitCode *int
	var lastProvider sql.NullString
	var projects, references, source, profile, channel, summary, choices, starts sql.NullString
	err := rows.Scan(&c.ID, &c.Title, &c.TitleLocked, &c.Agent, &c.WorkspacePath, &projects, &references, &c.ManagedWorkspace,
		&c.SessionID, &c.CreatedAt, &c.UpdatedAt, &exitCode, &exitAt, &c.PlanOnly, &c.TaskID, &c.PinnedAt, &c.ArchivedAt,
		&c.RoutineID, &c.ForkedFromID, &c.DiscussionID, &c.SquadRunID, &c.WorkspaceReadOnly, &c.HelperOf, &source,
		&profile, &c.ParentConversationID, &c.AgentCallID, &c.ModelProvider, &c.AutoInvestigationID, &channel, &choices, &summary, &starts, &lastProvider)
	if err != nil {
		return c, err
	}
	if exitAt != nil {
		c.LastExit = &conversationExit{Code: exitCode, At: *exitAt}
	}
	c.ProjectPaths = readJSON(projects, "[]", "[", "conversation projects")
	c.ProjectStarts = readJSON(starts, "{}", "{", "conversation project starts")
	var referencePaths []string
	if json.Unmarshal([]byte(references.String), &referencePaths) == nil && len(referencePaths) != 0 {
		c.ReferencePaths = json.RawMessage(references.String)
	}
	c.Source = readJSON(source, "null", "{", "conversation source")
	c.Profile = readJSON(profile, "null", "{", "conversation profile")
	c.Channel = readJSON(channel, "null", "{", "conversation channel")
	c.Context = readJSON(summary, "null", "{", "conversation context")
	var byAgent map[string]json.RawMessage
	if json.Unmarshal([]byte(choices.String), &byAgent) == nil {
		c.StoredChatOptions = json.RawMessage(choices.String)
		_ = json.Unmarshal(byAgent["allowBypass"], &c.AllowBypass)
		_ = json.Unmarshal(byAgent["authenticationAgent"], &c.AuthenticationAgent)
		var options ConversationChatOptions
		agentChoices := byAgent[c.Agent]
		if len(agentChoices) == 0 || json.Unmarshal(agentChoices, &options) == nil {
			if mode, found := byAgent["permissionMode"]; !found || json.Unmarshal(mode, &options.PermissionMode) == nil {
				c.ChatOptions = options
			}
		}
	}
	c.AuthPending = c.SessionID == nil && c.AuthenticationAgent == c.Agent &&
		(lastProvider.Valid != (c.ModelProvider != nil) || c.ModelProvider != nil && lastProvider.String != *c.ModelProvider)
	return c, nil
}

func (s *Store) SetConversationPermissionMode(ctx context.Context, id, mode string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE conversations SET
		chat_options = json_set(CASE WHEN json_valid(chat_options) THEN chat_options ELSE '{}' END, '$.permissionMode', ?)
		WHERE id = ?`, mode, id)
	return err
}

func (s *Store) PatchConversationChatOptions(ctx context.Context, id string, sessionID *string, patch json.RawMessage) error {
	result, err := s.db.ExecContext(ctx, `UPDATE conversations SET
		chat_options = json_patch(CASE WHEN json_valid(chat_options) THEN chat_options ELSE '{}' END, ?)
		WHERE id = ? AND session_id IS ?`, string(patch), id, sessionID)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil || count == 1 {
		return err
	}
	return protocol.Reject("chat-not-running", "the conversation session changed")
}

func (s *Store) SetConversationModel(ctx context.Context, c Conversation, provider, model, effort, account *string) error {
	patch, err := json.Marshal(map[string]any{
		"authenticationAgent": c.Agent,
		c.Agent:               map[string]*string{"account": account, "model": model, "effort": effort},
	})
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `UPDATE conversations SET model_provider = ?,
		chat_options = json_patch(CASE WHEN json_valid(chat_options) THEN chat_options ELSE '{}' END, ?)
		WHERE id = ? AND agent = ? AND session_id IS NULL AND archived_at IS NULL AND model_provider IS ?`,
		provider, string(patch), c.ID, c.Agent, c.ModelProvider)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil || count == 1 {
		return err
	}
	return protocol.Reject("conversation-running", "the conversation changed")
}

func (s *Store) RenameConversation(ctx context.Context, id, title string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE conversations SET title = ?, title_locked = 1, updated_at = ? WHERE id = ?`,
		title, s.now(), id)
	return err
}

func (s *Store) SetConversationPinned(ctx context.Context, id string, pinned bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE conversations
		SET pinned_at = CASE WHEN ? THEN COALESCE(pinned_at, ?) ELSE NULL END WHERE id = ?`, pinned, s.now(), id)
	return err
}

func (s *Store) CreateConversation(ctx context.Context, launch ChatLaunch, starts map[string]string, picked []string) error {
	projects, err := json.Marshal(launch.Projects)
	if err != nil {
		return err
	}
	startRefs := []byte("{}")
	if len(starts) != 0 {
		startRefs, err = json.Marshal(starts)
		if err != nil {
			return err
		}
	}
	references := "[]"
	if len(launch.References) != 0 {
		encoded, err := json.Marshal(launch.References)
		if err != nil {
			return err
		}
		references = string(encoded)
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if launch.RoutineID != nil {
			var enabled bool
			err := tx.QueryRowContext(ctx, "SELECT enabled FROM routines WHERE id = ?", *launch.RoutineID).Scan(&enabled)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				return protocol.Reject("routine-not-found", "no routine "+*launch.RoutineID)
			case err != nil:
				return err
			case !enabled:
				return protocol.Reject("routine-paused", "this routine is paused")
			}
		}
		now := s.now()
		if launch.HelperOf != nil {
			var eligible bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversations p
				WHERE p.id = ? AND p.helper_of IS NULL AND p.parent_conversation_id IS NULL
				AND p.discussion_id IS NULL AND p.squad_run_id IS NULL AND p.routine_id IS NULL
				AND p.channel IS NULL AND p.archived_at IS NULL
				AND NOT EXISTS(SELECT 1 FROM conversations h WHERE h.helper_of = p.id))`, *launch.HelperOf).Scan(&eligible); err != nil {
				return err
			}
			if !eligible {
				return protocol.Reject("invalid-params", "不能创建小助手或已有小助手")
			}
		}
		var source any
		if len(launch.Source) != 0 {
			source = string(launch.Source)
		}
		var profile any
		if len(launch.Profile) != 0 {
			profile = string(launch.Profile)
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO conversations
			(id, agent, title, title_locked, workspace_path, managed_workspace, project_paths, project_starts, chat_options, created_at, updated_at,
			 source, auto_investigation_id, agent_profile, workspace_read_only, model_provider, routine_id, helper_of,
			 reference_paths, parent_conversation_id, agent_call_id, squad_run_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, launch.ConversationID, launch.Agent, launch.Title,
			launch.TitleLocked, launch.CWD, launch.Managed, string(projects), string(startRefs), string(launch.ChatOptions), now, now, source,
			launch.AutoInvestigationID, profile, launch.WorkspaceReadOnly, launch.ModelProvider, launch.RoutineID, launch.HelperOf,
			references, launch.ParentConversationID, launch.AgentCallID, launch.SquadRunID)
		if err != nil {
			return err
		}
		for _, path := range picked {
			_, err := tx.ExecContext(ctx, `INSERT INTO known_repos(path, used_at) VALUES (?, ?)
				ON CONFLICT(path) DO UPDATE SET used_at = excluded.used_at`, path, now)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) SetConversationProjects(ctx context.Context, id, primary string, projects, picked []string, starts map[string]string) error {
	paths, err := json.Marshal(projects)
	if err != nil {
		return err
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		var saved sql.NullString
		if err := tx.QueryRowContext(ctx, "SELECT project_starts FROM conversations WHERE id = ?", id).Scan(&saved); err != nil {
			return err
		}
		previous := map[string]string{}
		_ = json.Unmarshal(readJSON(saved, "{}", "{", "project_starts"), &previous)
		for project, head := range starts {
			if previous[project] == "" {
				previous[project] = head
			}
		}
		startRefs, err := json.Marshal(previous)
		if err != nil {
			return err
		}
		now := s.now()
		changed, err := changedRows(tx.ExecContext(ctx, `UPDATE conversations SET project_paths = ?, project_starts = ?, updated_at = ?
			WHERE id = ? AND workspace_path = ? AND task_id IS NULL AND session_id IS NULL`,
			string(paths), string(startRefs), now, id, primary))
		if err != nil {
			return err
		}
		if !changed {
			return protocol.Reject("conversation-running", "conversation-running")
		}
		for _, path := range picked {
			if _, err := tx.ExecContext(ctx, `INSERT INTO known_repos(path, used_at) VALUES (?, ?)
				ON CONFLICT(path) DO UPDATE SET used_at = excluded.used_at`, path, now); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) HasChatStages(ctx context.Context, id string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM conversation_stages WHERE conversation_id = ?)", id).Scan(&exists)
	return exists, err
}

func (s *Store) SetConversationSource(ctx context.Context, id, title string, source json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, "UPDATE conversations SET source = ?, title = ?, title_locked = 1, updated_at = ? WHERE id = ?",
		string(source), title, s.now(), id)
	return err
}

func (s *Store) Conversations(ctx context.Context, filter ConversationFilter) ([]Conversation, error) {
	return s.conversations(ctx, ` WHERE (? OR c.task_id IS NULL) AND c.helper_of IS NULL
		AND c.discussion_id IS NULL AND c.channel IS NULL AND (? OR c.squad_run_id IS NULL)
		AND (? OR c.parent_conversation_id IS NULL) ORDER BY c.updated_at DESC`, filter.IncludeTasks, filter.IncludeSquads, filter.IncludeDelegates)
}

func (s *Store) WorktreeConversations(ctx context.Context) ([]Conversation, error) {
	return s.conversations(ctx, ` WHERE c.project_paths != '[]' AND c.project_paths IS NOT NULL ORDER BY c.updated_at DESC`)
}

func (s *Store) SessionConversations(ctx context.Context) ([]Conversation, error) {
	return s.conversations(ctx, ` WHERE c.session_id IS NOT NULL`)
}

func (s *Store) AllConversations(ctx context.Context) ([]Conversation, error) {
	return s.conversations(ctx, ` ORDER BY c.updated_at DESC`)
}

func (s *Store) conversations(ctx context.Context, suffix string, args ...any) ([]Conversation, error) {
	rows, err := s.db.QueryContext(ctx, conversationSelect+suffix, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := []Conversation{}
	for rows.Next() {
		c, err := readConversation(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, c)
	}
	return all, rows.Err()
}

func (s *Store) Conversation(ctx context.Context, id string) (Conversation, error) {
	rows, err := s.db.QueryContext(ctx, conversationSelect+" WHERE c.id = ?", id)
	if err != nil {
		return Conversation{}, err
	}
	defer rows.Close()
	if rows.Next() {
		return readConversation(rows)
	}
	if err := rows.Err(); err != nil {
		return Conversation{}, err
	}
	return Conversation{}, protocol.Reject("conversation-not-found", "no conversation "+id)
}

func (s *Store) ConversationHelper(ctx context.Context, id string) (*Conversation, error) {
	rows, err := s.conversations(ctx, " WHERE c.helper_of = ?", id)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

func conversationTree(ctx context.Context, db queryer, id string, task bool) ([]string, error) {
	root := "id = ?1"
	if task {
		root = "task_id = ?1 OR squad_run_id IN (SELECT id FROM squad_runs WHERE task_id = ?1)"
	}
	rows, err := db.QueryContext(ctx, `WITH RECURSIVE chats(id) AS (
		SELECT id FROM conversations WHERE `+root+`
		UNION
		SELECT c.id FROM conversations c JOIN chats ON c.helper_of = chats.id OR c.parent_conversation_id = chats.id
	) SELECT id FROM chats ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) TaskConversations(ctx context.Context, id string) ([]string, error) {
	return conversationTree(ctx, s.db, id, true)
}

func (s *Store) ConversationTree(ctx context.Context, id string) ([]string, error) {
	return conversationTree(ctx, s.db, id, false)
}

func (s *Store) DeleteFreeConversation(ctx context.Context, id string, stopped []string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		var taskID *string
		if err := tx.QueryRowContext(ctx, "SELECT task_id FROM conversations WHERE id = ?", id).Scan(&taskID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return protocol.Reject("conversation-not-found", "no conversation "+id)
			}
			return err
		}
		if taskID != nil {
			return protocol.Reject("task-conversation", "this conversation runs a task; go on from the task")
		}
		ids, err := conversationTree(ctx, tx, id, false)
		if err != nil {
			return err
		}
		if !slices.Equal(ids, stopped) {
			return protocol.Reject("conversation-running", "the conversation's members changed while being stopped")
		}
		return deleteStoppedChats(ctx, tx, ids)
	})
}

func deleteStoppedChats(ctx context.Context, tx *sql.Tx, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	chats, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM conversation_todos
		WHERE conversation_id IN (SELECT value FROM json_each(?))`, string(chats)); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM conversations
		WHERE id IN (SELECT value FROM json_each(?)) AND session_id IS NULL`, string(chats))
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != int64(len(ids)) {
		return protocol.Reject("conversation-running", "a conversation still has a session")
	}
	return nil
}
