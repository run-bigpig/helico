package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"

	"helico/internal/store"
)

func (s *Server) createDiscussion(ctx context.Context, raw json.RawMessage) (store.Discussion, error) {
	var input struct {
		Title, Topic, Requirements string
		ProjectPaths               []string
		Members                    []store.DiscussionMember
		Chair                      *int
		MaxRounds                  int
		Anonymous                  bool
		Format                     string
		Meeting                    *store.DiscussionMeeting
	}
	input.Format, input.MaxRounds, input.Requirements = "roundtable", 3, store.DefaultDiscussionRequirements
	fields, err := object(raw)
	if err != nil || json.Unmarshal(raw, &input) != nil {
		return store.Discussion{}, invalid("expected discussion parameters")
	}
	for _, name := range []string{"title", "requirements", "maxRounds", "anonymous", "format"} {
		if string(fields[name]) == "null" {
			return store.Discussion{}, invalid(name + " cannot be null")
		}
	}
	input.Title, input.Topic = strings.TrimSpace(input.Title), strings.TrimSpace(input.Topic)
	input.Requirements = strings.TrimSpace(input.Requirements)
	if input.Topic == "" || textLength(input.Topic) > 20_000 || textLength(input.Title) > 200 || textLength(input.Requirements) > 10_000 ||
		input.ProjectPaths == nil || len(input.ProjectPaths) > 10 || len(input.Members) < 2 || len(input.Members) > 5 ||
		input.Chair == nil || *input.Chair < 0 || *input.Chair >= len(input.Members) || input.MaxRounds < 1 || input.MaxRounds > 5 {
		return store.Discussion{}, invalid("invalid discussion topic, project, members or rounds")
	}
	if !slices.Contains([]string{"roundtable", "review", "research"}, input.Format) {
		return store.Discussion{}, invalid("invalid discussion format")
	}
	if err := validateDiscussionMeeting(input.Meeting, input.Format); err != nil {
		return store.Discussion{}, err
	}
	if input.Meeting != nil {
		if err := s.resolveDiscussionMedia(&input.Meeting.DiscussionMedia); err != nil {
			return store.Discussion{}, err
		}
	}
	projects, picked, err := s.resolveConversationProjects(input.ProjectPaths, nil)
	if err != nil {
		return store.Discussion{}, err
	}
	if input.Title == "" {
		input.Title = discussionTitle(input.Topic)
	}
	discussion := store.Discussion{ID: uuid.NewString(), Title: input.Title, Topic: input.Topic, Meeting: input.Meeting,
		Requirements: input.Requirements, Format: input.Format, Anonymous: input.Anonymous, MaxRounds: input.MaxRounds,
		LastRound: input.MaxRounds, ProjectPaths: encodeJSON(projects), Members: input.Members}
	if input.Format == "review" {
		discussion.LastRound = 2 + 2*input.MaxRounds
	}
	launches := make([]store.ChatLaunch, len(input.Members))
	for index, member := range input.Members {
		launch, err := s.prepareDiscussionMember(ctx, discussion.Title, &member, projects)
		if err != nil {
			return store.Discussion{}, err
		}
		if slices.ContainsFunc(discussion.Members[:index], func(previous store.DiscussionMember) bool {
			return strings.EqualFold(previous.Name, member.Name)
		}) {
			return store.Discussion{}, invalid("discussion member names must be unique")
		}
		member.Position = index
		discussion.Members[index], launches[index] = member, launch
	}
	discussion.ChairID = discussion.Members[*input.Chair].ID
	for index, launch := range launches {
		if launch.Managed {
			if err := os.MkdirAll(launch.CWD, 0700); err != nil {
				removeEmptyDiscussionWorkspaces(launches[:index])
				return store.Discussion{}, err
			}
		}
	}
	if err := s.db.CreateDiscussion(ctx, discussion, launches, picked); err != nil {
		removeEmptyDiscussionWorkspaces(launches)
		return store.Discussion{}, err
	}
	saved, err := s.announceDiscussion(ctx, discussion.ID)
	if err == nil {
		s.wakeDiscussion(discussion.ID)
	}
	return saved, err
}

func (s *Server) prepareDiscussionMember(ctx context.Context, title string, member *store.DiscussionMember, projects []string) (store.ChatLaunch, error) {
	member.Name, member.Role = strings.TrimSpace(member.Name), strings.TrimSpace(member.Role)
	if !slices.Contains(agentKinds, member.Agent) || !supportedChatAgent(member.Agent) || member.Name == "" ||
		textLength(member.Name) > 60 || textLength(member.Role) > 2000 {
		return store.ChatLaunch{}, invalid("invalid discussion member")
	}
	for _, choice := range []*string{member.Model, member.Effort} {
		if choice != nil {
			*choice = strings.TrimSpace(*choice)
			if *choice == "" || textLength(*choice) > 200 {
				return store.ChatLaunch{}, invalid("invalid discussion member options")
			}
		}
	}
	provider, _, err := s.modelProviderForStage(ctx, member.ModelProvider, "", member.Agent, true)
	if err != nil {
		return store.ChatLaunch{}, err
	}
	if provider != nil {
		if err := provider.validateOptions(member.Agent, member.Model, member.Effort); err != nil {
			return store.ChatLaunch{}, err
		}
	}
	member.ID, member.ConversationID = uuid.NewString(), uuid.NewString()
	cwd := filepath.Join(s.dataHome, "sessions", member.ConversationID, "workspace")
	if len(projects) != 0 {
		cwd = projects[0]
	}
	legacy := member.PermissionMode == nil
	mode := chatPermissionModes(member.Agent, false, true, false)[0]
	if !legacy {
		mode = *member.PermissionMode
		if !supportsChatMode(member.Agent, mode) {
			return store.ChatLaunch{}, invalid("unsupported discussion member permission mode")
		}
	}
	return store.ChatLaunch{ConversationID: member.ConversationID, Agent: member.Agent, Title: title + " · " + member.Name,
		TitleLocked: true, CWD: cwd, Managed: len(projects) == 0, WorkspaceReadOnly: legacy,
		ChatOptions: storedChatOptions(member.Agent, nil, taskChatOptions{PermissionMode: mode, Model: member.Model, Effort: member.Effort}, mode == "bypass")}, nil
}

func removeEmptyDiscussionWorkspaces(launches []store.ChatLaunch) {
	for _, launch := range launches {
		if launch.Managed {
			_ = os.Remove(launch.CWD)
			_ = os.Remove(filepath.Dir(launch.CWD))
		}
	}
}

func discussionTitle(topic string) string {
	line, _, _ := strings.Cut(topic, "\n")
	runes := []rune(strings.TrimSpace(line))
	return string(runes[:min(len(runes), 40)])
}
