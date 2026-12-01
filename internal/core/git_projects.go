package core

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"

	"helico/internal/fileops"
	"helico/internal/git"
	"helico/internal/protocol"
)

type gitWorkspace struct {
	Path            string   `json:"path"`
	Branch          *string  `json:"branch"`
	Detached        bool     `json:"detached"`
	Locked          bool     `json:"locked"`
	Missing         bool     `json:"missing"`
	TaskID          string   `json:"taskId,omitempty"`
	ConversationIDs []string `json:"conversationIds"`
	Planning        bool     `json:"planning"`
}

type gitProject struct {
	Project    string         `json:"project"`
	Directory  string         `json:"directory"`
	Workspaces []gitWorkspace `json:"workspaces"`
}

func readGitWorkspaces(ctx context.Context, dir string) ([]gitWorkspace, error) {
	data, err := git.ReadOutput(ctx, dir, maxGitChangeOutput, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	workspaces := []gitWorkspace{}
	for field := range strings.SplitSeq(data, "\x00") {
		if name, match := strings.CutPrefix(field, "worktree "); match {
			path := filepath.Clean(name)
			workspaces = append(workspaces, gitWorkspace{
				Path: path, Missing: !fileops.IsDirectory(path), ConversationIDs: []string{},
				Planning: strings.Contains(filepath.ToSlash(path)+"/", "/.planning/"),
			})
			continue
		}
		if len(workspaces) == 0 {
			continue
		}
		current := &workspaces[len(workspaces)-1]
		switch {
		case strings.HasPrefix(field, "branch "):
			branch := strings.TrimPrefix(strings.TrimPrefix(field, "branch "), "refs/heads/")
			current.Branch = &branch
		case field == "detached":
			current.Detached = true
		case field == "locked" || strings.HasPrefix(field, "locked "):
			current.Locked = true
		}
	}
	return workspaces, nil
}

func (s *Server) openGitProject(ctx context.Context, raw json.RawMessage) (gitProject, error) {
	var input struct{ Path string }
	if json.Unmarshal(raw, &input) != nil || !filepath.IsAbs(input.Path) {
		return gitProject{}, invalid("请选择项目的绝对路径。")
	}
	dir := git.CheckoutDirectory(ctx, filepath.Clean(input.Path))
	if dir == "" {
		if err := ctx.Err(); err != nil {
			return gitProject{}, err
		}
		return gitProject{}, protocol.Reject("repo-not-git", "这个目录不是 Git 工作区。")
	}
	workspaces, err := readGitWorkspaces(ctx, dir)
	if err != nil {
		return gitProject{}, err
	}
	indexes := make(map[string]int, len(workspaces))
	for index := range workspaces {
		if !workspaces[index].Missing {
			indexes[worktreePathKey(workspaces[index].Path)] = index
		}
	}
	paths := make(map[string]string)
	workspaceKey := func(path string) string {
		if known, found := paths[path]; found {
			return known
		}
		checkout := git.CheckoutDirectory(ctx, path)
		key := ""
		if checkout != "" {
			key = worktreePathKey(checkout)
		}
		paths[path] = key
		return key
	}
	tasks, err := s.db.Tasks(ctx, "")
	if err != nil {
		return gitProject{}, err
	}
	for _, task := range tasks {
		for _, repo := range task.Repos {
			if repo.WorktreePath != nil {
				if index, found := indexes[workspaceKey(*repo.WorktreePath)]; found && workspaces[index].TaskID == "" {
					workspaces[index].TaskID = task.ID
				}
			}
		}
	}
	conversations, err := s.db.WorktreeConversations(ctx)
	if err != nil {
		return gitProject{}, err
	}
	for _, conversation := range conversations {
		var projects []string
		if conversation.TaskID != nil || json.Unmarshal(conversation.ProjectPaths, &projects) != nil {
			continue
		}
		seen := make(map[int]bool)
		for _, project := range projects {
			if index, found := indexes[workspaceKey(project)]; found && !seen[index] {
				workspaces[index].ConversationIDs = append(workspaces[index].ConversationIDs, conversation.ID)
				seen[index] = true
			}
		}
	}
	main := dir
	if len(workspaces) > 0 {
		main = workspaces[0].Path
	}
	if err := s.db.RememberProject(ctx, main); err != nil {
		return gitProject{}, err
	}
	return gitProject{Project: main, Directory: dir, Workspaces: workspaces}, nil
}
