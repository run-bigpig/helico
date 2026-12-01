package core

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"

	"helico/internal/fileops"
	"helico/internal/git"
	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) resolveConversationProjects(paths, taken []string) ([]string, []string, error) {
	projects := make([]string, 0, len(paths))
	picked := make([]string, 0, len(paths))
	for _, path := range paths {
		if strings.TrimSpace(path) == "" {
			return nil, nil, invalid("projectPaths entries cannot be empty")
		}
		path, err := normalizeRepoPath(path, s.home)
		if err != nil {
			return nil, nil, err
		}
		if !fileops.IsDirectory(path) {
			return nil, nil, protocol.Reject("invalid-workspace", "project must be an existing absolute directory")
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return nil, nil, err
		}
		matches := func(project string) bool { return fileops.SameDirectory(project, resolved) }
		if slices.ContainsFunc(projects, matches) || slices.ContainsFunc(taken, matches) {
			return nil, nil, protocol.Reject("duplicate-project", "duplicate-project")
		}
		picked = append(picked, path)
		projects = append(projects, resolved)
	}
	return projects, picked, nil
}

func (s *Server) setAdditionalProjects(ctx context.Context, raw json.RawMessage) (store.Conversation, error) {
	var input struct {
		ID           string
		ProjectPaths []string
	}
	if json.Unmarshal(raw, &input) != nil || len(input.ID) != 36 || uuid.Validate(input.ID) != nil ||
		input.ProjectPaths == nil || len(input.ProjectPaths) > 9 {
		return store.Conversation{}, invalid("expected a conversation ID and up to nine additional project paths")
	}
	conversation, err := s.db.Conversation(ctx, input.ID)
	if err != nil {
		return conversation, err
	}
	if err := s.guardAgentCallConversation(ctx, conversation, "conversations.setAdditionalProjects"); err != nil {
		return conversation, err
	}
	switch {
	case conversation.TaskID != nil:
		return conversation, protocol.Reject("task-conversation", "this conversation runs a task; go on from the task")
	case string(conversation.Channel) != "null":
		return conversation, protocol.Reject("channel-managed", "this conversation answers a chat platform; change it from its agent")
	case conversation.SquadRunID != nil || conversation.ParentConversationID != nil:
		return conversation, protocol.Reject("squad-managed", "squad-managed")
	}
	unlock, err := s.lockConversationLaunches([]string{input.ID})
	if err != nil {
		return conversation, err
	}
	defer unlock()
	conversation, err = s.db.Conversation(ctx, input.ID)
	if err != nil {
		return conversation, err
	}
	if conversation.ManagedWorkspace {
		return conversation, protocol.Reject("managed-workspace", "managed-workspace")
	}
	if conversation.SessionID != nil {
		if _, err := s.readyDaemon(ctx); err != nil {
			return conversation, err
		}
		conversation, err = s.db.Conversation(ctx, input.ID)
		if err != nil {
			return conversation, err
		}
	}
	conversation = s.conversationView(conversation)
	live := conversation.SessionID != nil
	if live && (conversation.Chat == nil || conversation.Chat.Turn != "idle") {
		return conversation, protocol.Reject("chat-busy", "the agent is still working")
	}
	primary := conversation.WorkspacePath
	extras, picked, err := s.resolveConversationProjects(input.ProjectPaths, []string{primary})
	if err != nil {
		return conversation, err
	}
	projects := append([]string{primary}, extras...)
	var previous []string
	_ = json.Unmarshal(conversation.ProjectPaths, &previous)
	if slices.Equal(projects, previous) {
		return conversation, nil
	}
	if live {
		if err := s.stopConversationSession(ctx, input.ID, stopIdleChat); err != nil {
			return conversation, err
		}
	}
	var previousStarts map[string]string
	_ = json.Unmarshal(conversation.ProjectStarts, &previousStarts)
	starts := make(map[string]string)
	for _, project := range extras {
		if previousStarts[project] == "" {
			if head := git.Commit(ctx, project, "HEAD"); head != "" {
				starts[project] = head
			}
		}
	}
	if err := s.db.SetConversationProjects(ctx, input.ID, primary, projects, picked, starts); err != nil {
		return conversation, err
	}
	s.broadcastConversation(ctx, input.ID)
	if live {
		return s.launchFreeChat(ctx, input.ID, nil)
	}
	conversation, err = s.db.Conversation(ctx, input.ID)
	return s.conversationView(conversation), err
}
