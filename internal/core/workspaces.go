package core

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"

	"helico/internal/fileops"
	"helico/internal/git"
	"helico/internal/protocol"
	"helico/internal/store"
)

type repoStartOptions struct {
	Path     string   `json:"path"`
	Git      bool     `json:"git"`
	Current  *string  `json:"current"`
	Fallback *string  `json:"fallback"`
	Stacked  bool     `json:"stacked"`
	Refs     []string `json:"refs"`
}

type projectHead struct {
	Path     string  `json:"path"`
	Branch   *string `json:"branch"`
	Detached bool    `json:"detached"`
	*projectStatus
	oid        string
	conflicted bool
}

type projectStatus struct {
	Upstream *string `json:"upstream"`
	Ahead    int     `json:"ahead"`
	Behind   int     `json:"behind"`
	Changes  int     `json:"changes"`
}

func optionalText(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

func startOptionsForRepo(ctx context.Context, path, top, stacked string) repoStartOptions {
	out := repoStartOptions{Path: path, Refs: []string{}, Git: top != "", Stacked: stacked != ""}
	if top == "" {
		return out
	}
	out.Current = optionalText(git.HeadName(ctx, top))
	if stacked != "" {
		out.Fallback = optionalText("refs/heads/" + stacked)
	} else {
		out.Fallback = optionalText(git.OriginDefault(ctx, top))
	}
	out.Refs = projectRefs(ctx, top)
	return out
}

func projectRefs(ctx context.Context, top string) []string {
	branches := []string{}
	for _, prefix := range []string{"refs/heads", "refs/remotes"} {
		refs := git.Read(ctx, top, "for-each-ref", "--sort=-committerdate", "--count=300", "--format=%(refname)", prefix)
		for ref := range strings.SplitSeq(refs, "\n") {
			if ref != "" && !strings.HasSuffix(ref, "/HEAD") {
				branches = append(branches, ref)
			}
		}
	}
	return branches
}

func otherProjectWorktrees(ctx context.Context, dir, top string) (string, map[string]string) {
	var folder, main string
	elsewhere := map[string]string{}
	for line := range strings.SplitSeq(git.Read(ctx, dir, "worktree", "list", "--porcelain", "-z"), "\x00") {
		if path, found := strings.CutPrefix(line, "worktree "); found {
			folder = filepath.Clean(path)
			if main == "" {
				main = folder
			}
		} else if branch, found := strings.CutPrefix(line, "branch "); found && !fileops.SameDirectory(top, folder) {
			elsewhere[branch] = folder
		}
	}
	return main, elsewhere
}

func trackedProjectChanges(ctx context.Context, dir string) int {
	status := git.Read(ctx, dir, "status", "--porcelain", "--untracked-files=no")
	if status == "" {
		return 0
	}
	return strings.Count(status, "\n") + 1
}

func (s *Server) readProjectBranchOptions(ctx context.Context, path, conversationID string) (any, error) {
	top := git.Root(ctx, path)
	refs, sharedWith := []string{}, []string{}
	holders := map[string]any{}
	elsewhere := map[string]string{}
	var branch *string
	var changes int
	conversations, err := s.db.AllConversations(ctx)
	if err != nil {
		return nil, err
	}
	byProject := map[string][]store.Conversation{}
	projectPath := filepath.Clean(path)
	for _, conversation := range conversations {
		workspace := filepath.Clean(conversation.WorkspacePath)
		if conversation.WorkspacePath != "" {
			byProject[workspace] = append(byProject[workspace], conversation)
		}
		var projects []string
		_ = json.Unmarshal(conversation.ProjectPaths, &projects)
		shared := false
		for _, project := range projects {
			project = filepath.Clean(project)
			if project != workspace || conversation.WorkspacePath == "" {
				byProject[project] = append(byProject[project], conversation)
			}
			shared = shared || project == projectPath
		}
		if shared && conversation.ID != conversationID && conversation.SessionID != nil {
			sharedWith = append(sharedWith, conversation.Title)
		}
	}
	if top != "" {
		refs = projectRefs(ctx, top)
		branch = optionalText(git.Read(ctx, top, "symbolic-ref", "--quiet", "--short", "HEAD"))
		changes = trackedProjectChanges(ctx, top)
		var main string
		main, elsewhere = otherProjectWorktrees(ctx, top, top)
		root := filepath.Join(s.dataHome, "worktrees")
		realRoot, _ := filepath.EvalSymlinks(root)
		for ref, folder := range elsewhere {
			holder := map[string]any{"kind": "other"}
			switch {
			case fileops.SameDirectory(folder, main):
				holder["kind"] = "main"
			default:
				if owner := managedWorktreeOwner(byProject[folder], filepath.Base(filepath.Dir(folder))); owner != nil {
					_, managed := withinDirectory(root, folder)
					_, realManaged := withinDirectory(realRoot, folder)
					holder = map[string]any{
						"kind": "conversation", "conversationId": owner.ID, "title": owner.Title,
						"archived": owner.ArchivedAt != nil, "managed": managed || realRoot != "" && realManaged,
					}
				}
			}
			holders[ref] = holder
			// Keep the slash separators used by Git's worktree listing on Windows.
			elsewhere[ref] = filepath.ToSlash(folder)
		}
	}
	return map[string]any{"path": path, "git": top != "", "branch": branch, "changes": changes,
		"refs": refs, "elsewhere": elsewhere, "holders": holders, "sharedWith": sharedWith}, nil
}

func (s *Server) taskDependencies(ctx context.Context, ids []string) ([]protocol.Task, error) {
	dependencies := make([]protocol.Task, 0, len(ids))
	for _, id := range ids {
		dependency, err := s.db.Task(ctx, id)
		if err != nil {
			return nil, err
		}
		dependencies = append(dependencies, dependency)
	}
	return dependencies, nil
}

type branchesByRepo map[string]map[string]bool

func dependencyBranches(ctx context.Context, dependencies []protocol.Task) branchesByRepo {
	branches := branchesByRepo{}
	for _, dependency := range dependencies {
		for _, repo := range dependency.Repos {
			if repo.Branch == nil {
				continue
			}
			top := git.Root(ctx, repo.Path)
			if top == "" || !git.HasCommit(ctx, top, "refs/heads/"+*repo.Branch) {
				continue
			}
			if branches[top] == nil {
				branches[top] = map[string]bool{}
			}
			branches[top][*repo.Branch] = true
		}
	}
	return branches
}

func (branches branchesByRepo) only(top string) string {
	if len(branches[top]) == 1 {
		for branch := range branches[top] {
			return branch
		}
	}
	return ""
}

func (s *Server) taskStartOptions(ctx context.Context, task protocol.Task) ([]repoStartOptions, error) {
	dependencies, err := s.taskDependencies(ctx, task.DependsOn)
	if err != nil {
		return nil, err
	}
	stackable := dependencyBranches(ctx, dependencies)
	options := make([]repoStartOptions, 0, len(task.Repos))
	for _, repo := range task.Repos {
		top := git.Root(ctx, repo.Path)
		options = append(options, startOptionsForRepo(ctx, repo.Path, top, stackable.only(top)))
	}
	return options, nil
}

func taskBranches(ctx context.Context, task protocol.Task) []projectHead {
	heads := make([]projectHead, 0, len(task.Repos))
	for _, repo := range task.Repos {
		if repo.Reference {
			continue
		}
		head := projectHead{Path: repo.Path}
		if repo.WorktreePath != nil {
			readProjectHead(ctx, *repo.WorktreePath, &head)
		}
		heads = append(heads, head)
	}
	return heads
}

func readProjectHead(ctx context.Context, path string, head *projectHead) {
	parseProjectHead(git.Read(ctx, path, "status", "--porcelain=v2", "--branch"), head)
}

func parseProjectHead(status string, head *projectHead) {
	head.projectStatus = &projectStatus{}
	for line := range strings.SplitSeq(status, "\n") {
		switch {
		case strings.HasPrefix(line, "# branch.oid "):
			oid := strings.TrimPrefix(line, "# branch.oid ")
			if gitFullSHA.MatchString(oid) {
				head.oid = oid
			}
		case strings.HasPrefix(line, "# branch.head "):
			branch := strings.TrimPrefix(line, "# branch.head ")
			head.Detached = branch == "(detached)"
			head.Branch = optionalText(branch)
		case strings.HasPrefix(line, "# branch.upstream "):
			head.Upstream = optionalText(strings.TrimPrefix(line, "# branch.upstream "))
		case strings.HasPrefix(line, "# branch.ab "):
			counts := strings.Fields(strings.TrimPrefix(line, "# branch.ab "))
			if len(counts) == 2 {
				head.Ahead, _ = strconv.Atoi(strings.TrimPrefix(counts[0], "+"))
				head.Behind, _ = strconv.Atoi(strings.TrimPrefix(counts[1], "-"))
			}
		case line != "" && !strings.HasPrefix(line, "#"):
			head.Changes++
			head.conflicted = head.conflicted || strings.HasPrefix(line, "u ")
		}
	}
	if head.Detached {
		head.Branch = optionalText(head.oid[:min(7, len(head.oid))])
	}
}
