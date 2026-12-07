package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"helico/internal/fileops"
	"helico/internal/git"
	"helico/internal/protocol"
	"helico/internal/store"
)

type freeChatInput struct {
	taskChatOptions
	Agent        string
	ProjectPaths []string
	AllowBypass  bool
	DeferStart   bool
	Worktree     bool
	Branch       string
	ProfileID    string
	HelperOf     string
}

func (s *Server) createFreeChat(ctx context.Context, params json.RawMessage) (store.Conversation, error) {
	return s.createConversation(ctx, params, conversationOrigin{})
}

type conversationOrigin struct {
	ID, Title       string
	Source          json.RawMessage
	InvestigationID *string
	RoutineID       *string
}

func (s *Server) createConversation(ctx context.Context, params json.RawMessage, origin conversationOrigin) (store.Conversation, error) {
	fields, err := object(params)
	if err != nil {
		return store.Conversation{}, invalid("expected an object")
	}
	input := freeChatInput{taskChatOptions: taskChatOptions{PermissionMode: "acceptEdits"}}
	if json.Unmarshal(params, &input) != nil || input.ProjectPaths == nil || len(input.ProjectPaths) > 10 ||
		!slices.Contains(agentKinds, input.Agent) {
		return store.Conversation{}, invalid("expected an agent and up to 10 project paths")
	}
	if fields["permissionMode"] == nil && (input.Agent == "codearts" || input.Agent == "gemini" || input.Agent == "kimi" || input.Agent == "codebuddy" || input.Agent == "antigravity" || input.Agent == "cursor" || input.Agent == "zcode" || input.Agent == "pi") {
		input.PermissionMode = "ask"
	}
	for _, field := range []string{"allowBypass", "deferStart", "worktree", "branch", "permissionMode", "model", "effort",
		"modelProvider", "profileId", "helperOf", "account"} {
		if string(fields[field]) == "null" {
			return store.Conversation{}, invalid(field + " cannot be null")
		}
	}
	for _, field := range []struct {
		name  string
		value *string
		max   int
	}{
		{"model", input.Model, 200}, {"effort", input.Effort, 200},
		{"modelProvider", input.ModelProvider, 200},
		{"branch", &input.Branch, 500},
	} {
		if field.value != nil {
			*field.value = strings.TrimSpace(*field.value)
			if len(fields[field.name]) != 0 && (*field.value == "" || textLength(*field.value) > field.max) {
				return store.Conversation{}, invalid(field.name + " is out of range")
			}
		}
	}
	for _, field := range []string{"profileId", "helperOf"} {
		if value, found := fields[field]; found {
			var id string
			if json.Unmarshal(value, &id) != nil || len(id) != 36 || uuid.Validate(id) != nil {
				return store.Conversation{}, invalid(field + " must be a UUID")
			}
		}
	}
	var selectedProfile *agentProfile
	if input.ProfileID != "" {
		profile, err := s.readAgentProfile(ctx, input.ProfileID)
		if err != nil {
			return store.Conversation{}, err
		}
		switch {
		case profile.ArchivedAt != nil:
			return store.Conversation{}, protocol.Reject("profile-archived", "智能体已归档")
		case profile.Audience == "channels":
			return store.Conversation{}, protocol.Reject("profile-for-channels", "这个智能体只在聊天平台上回答")
		case profile.Agent != input.Agent:
			return store.Conversation{}, invalid("the selected profile uses a different Agent")
		}
		selectedProfile = &profile
		if input.Model == nil {
			input.Model = profile.Model
		}
		if input.Effort == nil {
			input.Effort = profile.Effort
		}
		if input.ModelProvider == nil {
			input.ModelProvider = profile.ModelProvider
		}
		if profile.Capability == "readOnly" {
			input.PermissionMode, input.AllowBypass = chatPermissionModes(input.Agent, false, true, false)[0], false
			if input.Worktree || input.Branch != "" {
				return store.Conversation{}, protocol.Reject("workspace-readonly", "read-only profiles do not change the project checkout")
			}
		}
	}
	switch {
	case !supportedChatAgent(input.Agent):
		return store.Conversation{}, protocol.Reject("agent-unavailable", input.Agent+" chat is unavailable")
	case input.Account != nil && !agentAccountID.MatchString(*input.Account):
		return store.Conversation{}, invalid("invalid account")
	case (input.Worktree || input.Branch != "") && len(input.ProjectPaths) == 0:
		return store.Conversation{}, protocol.Reject("missing-repo", "a worktree or branch needs a project")
	}
	if input.HelperOf != "" {
		if fields["permissionMode"] == nil {
			input.PermissionMode = "ask"
		}
		return s.createConversationHelper(ctx, input, origin)
	}
	if input.Account != nil {
		if err := s.requireConversationAccount(input.Agent, *input.Account, input.ModelProvider); err != nil {
			return store.Conversation{}, err
		}
	}
	if !supportsChatMode(input.Agent, input.PermissionMode) {
		return store.Conversation{}, protocol.Reject("chat-option-invalid", input.Agent+" has no permission mode "+input.PermissionMode)
	}
	if input.PermissionMode == "bypass" && !input.AllowBypass {
		input.PermissionMode = "acceptEdits"
		if input.Agent == "kimi" || input.Agent == "pi" {
			input.PermissionMode = "ask"
		}
	}
	effective := s.resolveDefaultModel(input.Agent, input.taskChatOptions)
	if provider, _, err := s.modelProviderForStage(ctx, effective.ModelProvider, "", input.Agent, true); err != nil {
		return store.Conversation{}, err
	} else if provider != nil {
		if err := provider.validateOptions(input.Agent, effective.Model, effective.Effort); err != nil {
			return store.Conversation{}, err
		}
	}

	id := uuid.NewString()
	if origin.ID != "" {
		id = origin.ID
	}
	s.worktreeWrites.Lock()
	releaseWorkspace := sync.OnceFunc(s.worktreeWrites.Unlock)
	defer releaseWorkspace()
	projects, picked, err := s.resolveConversationProjects(input.ProjectPaths, nil)
	if err != nil {
		return store.Conversation{}, err
	}
	var work []projectCommandWork
	var releaseGit func()
	if input.Worktree || input.Branch != "" {
		releaseGit, err = s.lockGitDirectories(ctx, projects, true)
		if err != nil {
			return store.Conversation{}, err
		}
		releaseGit = sync.OnceFunc(releaseGit)
		defer releaseGit()
	}
	if input.Worktree {
		projects, work, err = s.prepareConversationWorktrees(ctx, id, projects, input.Branch)
		if err != nil {
			return store.Conversation{}, err
		}
	} else if input.Branch != "" {
		if err := switchConversationBranch(ctx, projects[0], input.Branch); err != nil {
			return store.Conversation{}, err
		}
	}
	starts := make(map[string]string)
	for _, project := range projects {
		if head := git.Commit(ctx, project, "HEAD"); head != "" {
			starts[project] = head
		}
	}
	var cwd string
	if len(projects) == 0 {
		cwd = filepath.Join(s.dataHome, "sessions", id, "workspace")
		if err := os.MkdirAll(cwd, 0700); err != nil {
			return store.Conversation{}, err
		}
	} else {
		cwd = projects[0]
	}
	launch := store.ChatLaunch{
		ConversationID: id, Agent: input.Agent, Title: "新会话", Managed: len(projects) == 0,
		CWD: cwd, Projects: projects, ChatOptions: storedChatOptions(input.Agent, nil, input.taskChatOptions, input.AllowBypass),
		ModelProvider: input.ModelProvider,
	}
	if selectedProfile != nil {
		launch.Profile = encodeJSON(selectedProfile)
		launch.WorkspaceReadOnly = selectedProfile.Capability == "readOnly"
	}
	if origin.Title != "" {
		launch.Title, launch.TitleLocked = origin.Title, true
	}
	launch.Source, launch.AutoInvestigationID, launch.RoutineID = origin.Source, origin.InvestigationID, origin.RoutineID
	if err := s.db.CreateConversation(ctx, launch, starts, picked); err != nil {
		if launch.Managed {
			_ = os.Remove(cwd)
		}
		return store.Conversation{}, err
	}
	s.chatLaunching.Store(id, struct{}{})
	defer s.chatLaunching.Delete(id)
	if releaseGit != nil {
		releaseGit()
	}
	releaseWorkspace()
	if len(origin.Source) == 0 {
		s.broadcastConversation(ctx, id)
	}
	if len(work) != 0 {
		conn, err := s.sessionDaemon(ctx)
		if err != nil {
			return store.Conversation{}, err
		}
		s.runProjectWork(ctx, conn, id, "setup", work)
	}
	if input.DeferStart {
		return s.db.Conversation(ctx, id)
	}
	return s.launchFreeChat(ctx, id, &input.AllowBypass)
}

func (s *Server) continueFreeChat(ctx context.Context, params json.RawMessage) (store.Conversation, error) {
	var input struct {
		ID          string
		AllowBypass *bool
	}
	fields, err := object(params)
	if err != nil || json.Unmarshal(params, &input) != nil || len(input.ID) != 36 || uuid.Validate(input.ID) != nil {
		return store.Conversation{}, invalid("id must be a UUID")
	}
	if string(fields["allowBypass"]) == "null" {
		return store.Conversation{}, invalid("allowBypass must be a boolean")
	}
	s.agentDelegation.mu.Lock()
	defer s.agentDelegation.mu.Unlock()
	current, err := s.db.Conversation(ctx, input.ID)
	if err != nil {
		return store.Conversation{}, err
	}
	if err := s.guardAgentCallConversation(ctx, current, "conversations.continue"); err != nil {
		return store.Conversation{}, err
	}
	conversation, err := s.startFreeChat(ctx, input.ID, input.AllowBypass)
	if err == nil && conversation.AutoInvestigationID != nil {
		err = s.automatic.TakeOver(ctx, input.ID)
	}
	return conversation, err
}

func (s *Server) startFreeChat(ctx context.Context, id string, allowBypass *bool) (store.Conversation, error) {
	conversation, err := s.db.Conversation(ctx, id)
	if err != nil {
		return conversation, err
	}
	if s.investigationPreparation(conversation) != nil {
		return conversation, protocol.Reject("conversation-preparing", "the issue is still being fetched")
	}
	if _, launching := s.chatLaunching.LoadOrStore(id, struct{}{}); launching {
		return store.Conversation{}, protocol.Reject("conversation-running", "conversation-running")
	}
	defer s.chatLaunching.Delete(id)
	return s.launchFreeChat(ctx, id, allowBypass)
}

func (s *Server) launchFreeChat(ctx context.Context, id string, allowBypass *bool) (store.Conversation, error) {
	return s.launchManagedChat(ctx, id, allowBypass, "", "", nil)
}

func (s *Server) launchManagedChat(ctx context.Context, id string, allowBypass *bool, callID, squadRunID string, readable []string) (store.Conversation, error) {
	conversation, err := s.db.Conversation(ctx, id)
	if err != nil {
		return conversation, err
	}
	switch {
	case conversation.ArchivedAt != nil:
		return conversation, protocol.Reject("conversation-archived", "take the conversation out of the archive first")
	case conversation.TaskID != nil:
		return conversation, protocol.Reject("task-conversation", "this conversation runs a task; go on from the task")
	case string(conversation.Channel) != "null":
		return conversation, protocol.Reject("channel-managed", "this conversation answers a chat platform; change it from its agent")
	case conversation.ParentConversationID != nil && (callID == "" || derefText(conversation.AgentCallID) != callID):
		return conversation, protocol.Reject("agent-call-managed", "请在主会话管理委派")
	case conversation.SquadRunID != nil && derefText(conversation.SquadRunID) != squadRunID:
		return conversation, protocol.Reject("squad-managed", "squad-managed")
	case !supportedChatAgent(conversation.Agent):
		return conversation, protocol.Reject("agent-unavailable", conversation.Agent+" chat is unavailable")
	}
	if conversation.DiscussionID != nil {
		archived, err := s.db.DiscussionArchived(ctx, *conversation.DiscussionID)
		if err != nil {
			return conversation, err
		}
		if archived {
			return conversation, protocol.Reject("discussion-archived", "take the group chat out of the archive first")
		}
	}
	conn, err := s.readyDaemon(ctx)
	if err != nil {
		return conversation, err
	}
	conversation, err = s.db.Conversation(ctx, id)
	if err != nil || conversation.SessionID != nil {
		return s.conversationView(conversation), err
	}
	if allowBypass != nil {
		conversation.AllowBypass = *allowBypass
	}
	options := resumedChatOptions(conversation, conversation.PlanOnly, conversation.AllowBypass)
	var projects, references []string
	_ = json.Unmarshal(conversation.ProjectPaths, &projects)
	_ = json.Unmarshal(conversation.ReferencePaths, &references)
	var additional []string
	if len(projects) > 1 {
		additional = projects[1:]
	}
	launch := store.ChatLaunch{
		ConversationID: id, Agent: conversation.Agent, Title: conversation.Title,
		TitleLocked: conversation.TitleLocked, Managed: conversation.ManagedWorkspace, PlanOnly: conversation.PlanOnly,
		CWD: conversation.WorkspacePath, Projects: projects, References: references, Readable: readable, ChatOptions: conversation.StoredChatOptions,
		Profile: conversation.Profile, WorkspaceReadOnly: conversation.WorkspaceReadOnly, HelperOf: conversation.HelperOf,
	}
	ws := taskWorkspace{CWD: launch.CWD, ExtraDirs: additional, ReferenceDirs: references}
	stage, err := s.resumeConversationStage(ctx, conn, conversation, launch, ws, options, conversation.AllowBypass, "")
	if err != nil {
		return conversation, err
	}
	stage.mu.Lock()
	stage.starting = false
	stage.mu.Unlock()
	s.broadcastConversation(ctx, id)
	conversation, err = s.db.Conversation(ctx, id)
	return s.conversationView(conversation), err
}

func (s *Server) prepareConversationWorktrees(ctx context.Context, id string, projects []string, branch string) ([]string, []projectCommandWork, error) {
	repos := make([]workspaceRepo, 0, len(projects))
	for _, project := range projects {
		top := git.Root(ctx, project)
		if top == "" {
			return nil, nil, protocol.Reject("worktree-not-git", "not a git repo: "+project)
		}
		for _, repo := range repos {
			if fileops.SameDirectory(repo.top, top) {
				return nil, nil, protocol.Reject("repo-duplicate", "two entries point into the same git repo")
			}
		}
		repos = append(repos, workspaceRepo{top: top})
	}
	setups, err := s.requireTrustedSetups(repos)
	if err != nil {
		return nil, nil, err
	}
	base := "HEAD"
	if branch != "" {
		if !branchRef.MatchString(branch) {
			return nil, nil, protocol.Reject("start-not-found", branch+" is not a branch")
		}
		start, _, err := resolveTaskStart(ctx, repos[0].top, &branch, "", time.Now().UnixMilli())
		if err != nil {
			return nil, nil, err
		}
		base = start.Commit
	}
	type checkout struct {
		top     string
		dir     string
		created bool
	}
	shortID := id[:8]
	topic := "helico/" + shortID
	root := filepath.Join(s.dataHome, "worktrees", shortID)
	taken := map[string]bool{}
	live := make([]string, 0, len(repos))
	made := make([]checkout, 0, len(repos))
	work := []projectCommandWork{}
	for index, repo := range repos {
		top := repo.top
		dir := filepath.Join(root, uniqueWorktreeName(filepath.Base(top), taken))
		create := !git.HasCommit(ctx, top, "refs/heads/"+topic)
		ref := "HEAD"
		if index == 0 {
			ref = base
		}
		args := []string{"--quiet", dir, topic}
		if create {
			args = []string{"--quiet", "--no-track", "-b", topic, dir, ref}
		}
		if err = addWorktree(ctx, top, dir, args...); err != nil {
			break
		}
		made = append(made, checkout{top: top, dir: dir, created: create})
		resolved, resolveErr := filepath.EvalSymlinks(dir)
		if resolveErr != nil {
			err = resolveErr
			break
		}
		live = append(live, resolved)
		if config, found := setups[top]; found {
			work = append(work, projectCommandWork{top, resolved, config})
		}
	}
	if err != nil {
		cleanup, cancel := context.WithTimeout(s.ctx, 10*time.Second)
		defer cancel()
		for _, checkout := range made {
			if worktreeGit(cleanup, checkout.top, "worktree", "remove", "--", checkout.dir) == nil && checkout.created {
				_ = worktreeGit(cleanup, checkout.top, "branch", "-d", "--", topic)
			}
		}
		_ = os.Remove(root)
		return nil, nil, err
	}
	return live, work, nil
}

func switchConversationBranch(ctx context.Context, dir, ref string) error {
	if !branchRef.MatchString(ref) || !git.HasCommit(ctx, dir, ref) {
		return protocol.Reject("branch-not-found", ref+" is not a branch here")
	}
	if trackedProjectChanges(ctx, dir) > 0 {
		return protocol.Reject("uncommitted-changes", "commit or stash the changes first")
	}
	name := strings.TrimPrefix(ref, "refs/heads/")
	remote := strings.TrimPrefix(ref, "refs/remotes/")
	if remote != ref {
		_, name, _ = strings.Cut(remote, "/")
	}
	local := "refs/heads/" + name
	top := git.Root(ctx, dir)
	_, elsewhere := otherProjectWorktrees(ctx, dir, top)
	if folder := elsewhere[local]; folder != "" {
		return protocol.Reject("branch-elsewhere", name+" is checked out in "+folder)
	}
	args := []string{"switch", "--quiet", "--", name}
	if remote != ref && !git.HasCommit(ctx, dir, local) {
		args = []string{"switch", "--quiet", "--track", "--", remote}
	}
	if err := worktreeGit(ctx, dir, args...); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return protocol.Reject("branch-switch-failed", err.Error())
	}
	return nil
}
