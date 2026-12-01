package core

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"

	"helico/internal/protocol"
)

type taskFields struct {
	ID         string
	Title      *string
	Details    *string
	Repos      *[]string
	DependsOn  *[]string
	Agent      json.RawMessage
	SquadID    json.RawMessage
	AutoRun    *bool
	Launch     map[string]json.RawMessage
	Starts     []taskRepoStart
	References []taskRepoReference
	Images     json.RawMessage
}

type taskRepoStart struct {
	Path string
	Ref  *string
}

type taskRepoReference struct {
	Path      string
	Reference bool
}

var agentKinds = []string{"claude", "codex", "cursor", "opencode", "pi", "dsh", "antigravity", "zcode", "kimi", "gemini", "codebuddy", "codearts"}
var branchRef = regexp.MustCompile(`^refs/(heads|remotes)/[^\s]+$`)

func invalid(message string) *protocol.RPCError {
	return &protocol.RPCError{Code: -32602, Message: message, Data: &protocol.ErrorData{Reason: "invalid-params"}}
}

func normalizedTitle(value *string) bool {
	if value == nil {
		return false
	}
	*value = strings.TrimSpace(*value)
	return *value != "" && textLength(*value) <= 200
}

func textLength(value string) int { return len(utf16.Encode([]rune(value))) }

func optionalTaskReason(raw json.RawMessage) (*string, error) {
	var issues taskParamIssues
	reason := issues.taskReason(raw)
	return reason, issues.err()
}

func normalizeRepoPath(path, home string) (string, error) {
	return resolveRepoPath(strings.TrimSpace(path), home)
}

func resolveRepoPath(path, home string) (string, error) {
	expanded := path
	switch {
	case path == "~":
		expanded = home
	case strings.HasPrefix(path, "~/"), strings.HasPrefix(path, `~\`):
		expanded = filepath.Join(home, path[1:])
	}
	if !filepath.IsAbs(expanded) {
		return "", protocol.Reject("repo-path-not-absolute", "repo path must be absolute: "+path)
	}
	return filepath.Clean(expanded), nil
}

func updateDependencies(task *protocol.Task, refs []string, resolve func(string) (protocol.Task, error)) error {
	ids := make([]string, 0, len(refs))
	seen := map[string]bool{}
	for _, ref := range refs {
		dependency, err := resolve(strings.TrimSpace(ref))
		if err != nil {
			return err
		}
		if !seen[dependency.ID] {
			ids = append(ids, dependency.ID)
			seen[dependency.ID] = true
		}
	}
	seen = map[string]bool{}
	check := slices.Clone(ids)
	for len(check) > 0 {
		id := check[len(check)-1]
		check = check[:len(check)-1]
		if id == task.ID {
			return protocol.Reject("dependency-cycle", "a task cannot depend on itself, directly or through others")
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		dependency, err := resolve(id)
		if err != nil {
			return err
		}
		check = append(check, dependency.DependsOn...)
	}
	task.DependsOn = ids
	return nil
}

func projectEditError(status protocol.TaskStatus) error {
	switch status {
	case protocol.Running:
		return protocol.Reject("task-running", "task-running")
	case protocol.Abandoned:
		return protocol.Reject("task-abandoned", "task-abandoned")
	}
	return nil
}

func updateRepos(task *protocol.Task, paths []string, home string) error {
	if err := projectEditError(task.Status); err != nil {
		return err
	}
	known := make(map[string]protocol.TaskRepo)
	for _, repo := range task.Repos {
		known[repo.Path] = repo
	}
	repos := make([]protocol.TaskRepo, 0, len(paths))
	seen := make(map[string]bool)
	for _, value := range paths {
		path, err := normalizeRepoPath(value, home)
		if err != nil {
			return err
		}
		if seen[path] {
			continue
		}
		seen[path] = true
		repo := known[path]
		repo.Path = path
		if len(repos) == 0 {
			repo.Reference = false
		}
		repos = append(repos, repo)
	}
	primary := func(items []protocol.TaskRepo) string {
		if len(items) == 0 {
			return ""
		}
		return items[0].Path
	}
	if task.ConversationID != nil && primary(task.Repos) != primary(repos) {
		return protocol.Reject("primary-fixed", "primary-fixed")
	}
	task.Repos = repos
	return nil
}

func repoForUpdate(task *protocol.Task, path, home string) (int, error) {
	normalized, err := normalizeRepoPath(path, home)
	if err != nil {
		return 0, err
	}
	for i, repo := range task.Repos {
		if repo.Path == normalized {
			return i, nil
		}
	}
	return 0, protocol.Reject("repo-not-found", normalized+" is not one of the task's repos")
}

func (s *Server) saveTask(ctx context.Context, id string, create bool, input taskFields) (protocol.Task, error) {
	launch := input.Launch
	var squadID, squadAgent *string
	if len(input.SquadID) > 0 && string(input.SquadID) != "null" {
		_ = json.Unmarshal(input.SquadID, &squadID)
		squad, err := s.readSquad(ctx, *squadID)
		if err != nil {
			return protocol.Task{}, err
		}
		leader, found := squadMemberByID(squad, squad.LeaderID)
		if !found {
			return protocol.Task{}, protocol.Reject("squad-leader-read-only", "团队没有可用队长")
		}
		squadAgent = &leader.Agent
	}
	var images json.RawMessage
	if create {
		resolved, err := s.resolveTaskImages(input.Images, false)
		if err != nil {
			return protocol.Task{}, err
		}
		images = encodeJSON(resolved)
	}
	// The caller holds taskWrites. A start, redo or handoff for this task cannot change
	// the conversation between this read and the task update.
	var fixedProvider *string
	if !create && (launch != nil || len(input.Agent) > 0 || squadAgent != nil) {
		current, err := s.db.Task(ctx, id)
		if err != nil {
			return protocol.Task{}, err
		}
		if current.ConversationID != nil {
			conversation, err := s.db.Conversation(ctx, *current.ConversationID)
			if err != nil {
				return protocol.Task{}, err
			}
			fixedProvider = conversation.ModelProvider
		}
	}
	return s.db.SaveTask(ctx, id, create, func(task *protocol.Task, resolve func(string) (protocol.Task, error)) error {
		if create {
			task.Images = images
		}
		if input.Title != nil && task.Title != *input.Title {
			task.Title = *input.Title
			task.Slug = nil
		}
		if input.Details != nil {
			task.Details = *input.Details
		}
		if len(input.Agent) > 0 {
			var agent *string
			if err := json.Unmarshal(input.Agent, &agent); err != nil {
				return invalid(err.Error())
			}
			if task.SquadID != nil && string(input.SquadID) != "null" && !equalAgent(task.Agent, agent) {
				return protocol.Reject("squad-managed", "团队任务沿用队长的智能体")
			}
			if !create && launch == nil && !equalAgent(task.Agent, agent) {
				launch = make(map[string]json.RawMessage)
			}
			task.Agent = agent
		}
		if len(input.SquadID) > 0 {
			if !sameText(task.SquadID, squadID) && task.Status != protocol.Pending {
				return protocol.Reject("squad-busy", "开发开始后不能更换团队")
			}
			task.SquadID = squadID
		}
		if squadAgent != nil {
			task.Agent = squadAgent
			if !create {
				launch = map[string]json.RawMessage{"permissionMode": json.RawMessage(`"ask"`)}
			}
		}
		if launch != nil {
			if task.ConversationID != nil {
				launch["modelProvider"] = encodeJSON(fixedProvider)
			}
			task.Launch = encodeJSON(launch)
		}
		if input.Repos != nil {
			if err := updateRepos(task, *input.Repos, s.home); err != nil {
				return err
			}
		}
		referenceValues := make(map[int]bool, len(input.References))
		var referenceOrder []int
		for _, field := range input.References {
			index, err := repoForUpdate(task, field.Path, s.home)
			if err != nil {
				return err
			}
			if _, exists := referenceValues[index]; !exists {
				referenceOrder = append(referenceOrder, index)
			}
			referenceValues[index] = field.Reference
		}
		for _, index := range referenceOrder {
			value := referenceValues[index]
			repo := &task.Repos[index]
			if repo.Reference == value {
				continue
			}
			if err := projectEditError(task.Status); err != nil {
				return err
			}
			if index == 0 {
				return protocol.Reject("primary-reference", "primary-reference")
			}
			if !repo.Reference && (repo.Branch != nil || repo.WorktreePath != nil) {
				return protocol.Reject("worktree-exists", "worktree-exists")
			}
			repo.Reference, repo.StartRef = value, nil
		}
		for _, field := range input.Starts {
			index, err := repoForUpdate(task, field.Path, s.home)
			if err != nil {
				return err
			}
			repo := &task.Repos[index]
			if err := projectEditError(task.Status); err != nil {
				return err
			}
			if repo.Branch != nil {
				return protocol.Reject("branch-exists", "branch-exists")
			}
			if field.Ref != nil && *field.Ref != "HEAD" && !branchRef.MatchString(*field.Ref) {
				return protocol.Reject("invalid-start", *field.Ref+" is not a branch to start from")
			}
			if field.Ref != nil && repo.Reference {
				return protocol.Reject("repo-reference", repo.Path+" is only read, where it is")
			}
			repo.StartRef = field.Ref
		}
		if input.DependsOn != nil {
			if err := updateDependencies(task, *input.DependsOn, resolve); err != nil {
				return err
			}
		}
		if input.AutoRun != nil {
			if *input.AutoRun {
				if len(task.DependsOn) == 0 {
					return protocol.Reject("missing-dependencies", "missing-dependencies")
				}
				if err := checkTaskSchedule(*task); err != nil {
					return err
				}
			}
			task.AutoRun = *input.AutoRun
		}
		return nil
	})
}

func equalAgent(a, b *string) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}
