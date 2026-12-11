package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sync/errgroup"

	"helico/internal/git"
	"helico/internal/protocol"
)

type gitTarget struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Project string `json:"project"`
}

type gitBranch struct {
	Ref       string  `json:"ref"`
	Name      string  `json:"name"`
	Remote    *string `json:"remote"`
	SHA       string  `json:"sha"`
	Upstream  *string `json:"upstream"`
	Worktree  *string `json:"worktree"`
	Protected bool    `json:"protected"`
	Favorite  bool    `json:"favorite"`
	Ahead     *int    `json:"ahead,omitempty"`
	Behind    *int    `json:"behind,omitempty"`
}

type gitTag struct {
	Ref  string `json:"ref"`
	Name string `json:"name"`
	SHA  string `json:"sha"`
}

type gitStatus struct {
	Git            bool             `json:"git"`
	Directory      string           `json:"directory"`
	Branch         *string          `json:"branch"`
	Head           *string          `json:"head"`
	Upstream       *string          `json:"upstream"`
	Ahead          int              `json:"ahead"`
	Behind         int              `json:"behind"`
	Changes        int              `json:"changes"`
	Files          []gitWorkingFile `json:"files,omitzero"`
	Branches       []gitBranch      `json:"branches"`
	Remotes        []string         `json:"remotes"`
	Blocker        *string          `json:"blocker"`
	Operation      *string          `json:"operation"`
	Conflicts      []string         `json:"conflicts"`
	Rebase         *bool            `json:"rebase,omitempty"`
	Picking        string           `json:"picking,omitempty"`
	Tags           []gitTag         `json:"tags,omitzero"`
	RecentBranches []string         `json:"recentBranches,omitzero"`
	TaskID         string           `json:"taskId,omitempty"`
	ReadOnly       *bool            `json:"readOnly,omitempty"`
	agentBusy      bool
}

func (s *Server) gitDirectory(ctx context.Context, target gitTarget) (string, error) {
	if target.Project == "" || target.Kind != "project" && target.ID == "" {
		return "", invalid("expected a Git target")
	}
	switch target.Kind {
	case "project":
		if !filepath.IsAbs(target.Project) {
			return "", invalid("请选择项目的绝对路径。")
		}
		return filepath.Clean(target.Project), nil
	case "task":
		task, err := s.db.Task(ctx, target.ID)
		if err != nil {
			return "", err
		}
		for _, repo := range task.Repos {
			if repo.Path == target.Project {
				if repo.WorktreePath != nil {
					return *repo.WorktreePath, nil
				}
				return "", protocol.Reject("git-no-worktree", "任务 worktree 不存在，请先开始执行任务。")
			}
		}
	case "conversation":
		conversation, err := s.db.Conversation(ctx, target.ID)
		if err != nil {
			return "", err
		}
		if conversation.TaskID != nil {
			return "", protocol.Reject("task-conversation", "请从任务的分支页管理 worktree。")
		}
		var projectPaths []string
		if json.Unmarshal(conversation.ProjectPaths, &projectPaths) == nil && slices.Contains(projectPaths, target.Project) {
			return target.Project, nil
		}
	default:
		return "", invalid("unknown Git target")
	}
	return "", protocol.Reject("repo-not-found", "项目不属于这个任务或会话。")
}

var gitFavoriteRef = regexp.MustCompile(`^refs/(heads|remotes)/\S+$`)

func (s *Server) favoriteGitBranch(ctx context.Context, raw json.RawMessage) (any, error) {
	var input struct {
		gitTarget
		Ref      string
		Favorite *bool
	}
	if json.Unmarshal(raw, &input) != nil || input.Favorite == nil || input.Ref == "" || textLength(input.Ref) > 500 {
		return nil, invalid("expected a Git branch and favorite state")
	}
	dir, err := s.gitDirectory(ctx, input.gitTarget)
	if err != nil {
		return nil, err
	}
	key := git.RepositoryKey(ctx, dir)
	if key == "" {
		return nil, protocol.Reject("repo-not-git", "这个目录不是 Git 工作区。")
	}
	if !gitFavoriteRef.MatchString(input.Ref) || git.Commit(ctx, dir, input.Ref) == "" {
		return nil, protocol.Reject("branch-not-found", "引用已不存在，请刷新分支列表。")
	}
	if err := s.db.SetGitFavorite(ctx, key, input.Ref, *input.Favorite); err != nil {
		return nil, err
	}
	s.broadcastGitChanged()
	return terminalOK, nil
}

func (s *Server) gitStatusCall(ctx context.Context, raw json.RawMessage) (any, error) {
	input, err := parseGitQueryParams("git.status", raw)
	if err != nil {
		return nil, err
	}
	dir, err := s.gitDirectory(ctx, input.gitTarget)
	if err != nil {
		return nil, err
	}
	key := "status:" + dir + ":" + strconv.FormatUint(s.gitStatusRevision.Load(), 10)
	return s.gitInspection(ctx, key, func(ctx context.Context) (any, error) { return s.readGitStatus(ctx, dir) })
}

func (s *Server) readGitStatus(ctx context.Context, dir string) (gitStatus, error) {
	return s.readGitStatusFor(ctx, dir, git.InspectCheckout(ctx, dir), "")
}

func (s *Server) readGitStatusFor(ctx context.Context, dir string, paths git.Checkout, ownConversation string) (gitStatus, error) {
	status := gitStatus{Directory: dir, Branches: []gitBranch{}, Remotes: []string{}, Conflicts: []string{}}
	key := paths.Key
	if key == "" {
		return status, ctx.Err()
	}
	status.Git = true
	status.Tags = []gitTag{}
	status.RecentBranches = []string{}
	if paths.Directory != "" {
		status.Directory = paths.Directory
	}
	// Each inspection is read-only. Starting them together avoids waiting on
	// repeated Git process startup before a status refresh can complete.
	var workspaces []gitWorkspace
	var porcelain, listing, reflog string
	reads, readCtx := errgroup.WithContext(ctx)
	reads.SetLimit(4)
	reads.Go(func() error {
		var err error
		workspaces, err = readGitWorkspaces(readCtx, dir)
		return err
	})
	reads.Go(func() error {
		var err error
		porcelain, err = git.ReadOutput(readCtx, dir, maxGitChangeOutput, "status", "--porcelain=v2", "--branch", "--untracked-files=all", "-z")
		return err
	})
	reads.Go(func() error {
		var err error
		listing, err = git.ReadOutput(readCtx, dir, maxGitChangeOutput, "for-each-ref", "--sort=-committerdate",
			"--format=%(refname)%00%(objectname)%00%(upstream)%00%(upstream:track,nobracket)%00%(objecttype)%00%(*objectname)%00%(*objecttype)",
			"refs/heads", "refs/remotes", "refs/tags")
		return err
	})
	reads.Go(func() error {
		status.Operation, status.Rebase, status.Picking = readGitOperationStatus(paths.GitDir)
		if status.Rebase == nil {
			status.Rebase = new(false)
		}
		return nil
	})
	reads.Go(func() error {
		status.Remotes = strings.Fields(git.Read(readCtx, dir, "remote"))
		return nil
	})
	reads.Go(func() error {
		reflog = git.Read(readCtx, dir, "reflog", "show", "--format=%gs", "--max-count=500", "HEAD")
		return nil
	})
	if err := reads.Wait(); err != nil {
		return status, err
	}
	holders, workspacePaths := map[string]string{}, make(map[string]bool, len(workspaces))
	for _, workspace := range workspaces {
		if workspace.Branch != nil {
			holders["refs/heads/"+*workspace.Branch] = filepath.ToSlash(workspace.Path)
		}
		workspacePaths[worktreePathKey(workspace.Path)] = true
	}
	favorites, err := s.db.GitFavorites(ctx, key)
	if err != nil {
		return status, err
	}
	protected, binding, busy, err := s.gitWorktreeBindings(ctx, workspacePaths, status.Directory, ownConversation)
	if err != nil {
		return status, err
	}
	status.TaskID = binding
	status.agentBusy = busy || s.gitAgentStarting(status.Directory)
	if status.agentBusy {
		status.Blocker = optionalText("Agent 正在处理、等待批准或启动，请等这一轮结束。")
	} else if s.gitWriteInProgress(key) {
		status.Blocker = optionalText("Git 操作进行中。")
	}
	readOnly := strings.Contains(filepath.ToSlash(status.Directory)+"/", "/.planning/")
	status.ReadOnly = &readOnly
	var head projectHead
	status.Files, head = parseGitWorkingStatus(porcelain)
	if !head.Detached {
		status.Branch = head.Branch
	}
	status.Head = optionalText(head.oid)
	status.Upstream, status.Ahead, status.Behind, status.Changes = head.Upstream, head.Ahead, head.Behind, head.Changes
	if status.Remotes == nil {
		status.Remotes = []string{}
	}
	if status.Operation != nil || head.conflicted {
		status.Conflicts, err = readGitConflictFiles(ctx, dir)
		if err != nil {
			return status, err
		}
	}
	locals := map[string]bool{}
	for line := range strings.SplitSeq(strings.TrimRight(listing, "\n"), "\n") {
		fields := strings.Split(line, "\x00")
		if len(fields) != 7 {
			continue
		}
		ref, sha, upstream, track := fields[0], fields[1], fields[2], fields[3]
		if name, isTag := strings.CutPrefix(ref, "refs/tags/"); isTag {
			if fields[6] == "commit" {
				sha = fields[5]
			} else if fields[4] != "commit" {
				continue
			}
			status.Tags = append(status.Tags, gitTag{Ref: ref, Name: name, SHA: sha})
			continue
		}
		branch := gitBranch{Ref: ref, SHA: sha, Upstream: optionalText(upstream), Worktree: optionalText(holders[ref]),
			Protected: protected[ref], Favorite: favorites[ref]}
		if name, local := strings.CutPrefix(ref, "refs/heads/"); local {
			branch.Name, locals[ref] = name, true
		} else if path, remote := strings.CutPrefix(ref, "refs/remotes/"); remote {
			remoteName, name, found := strings.Cut(path, "/")
			if !found || name == "HEAD" {
				continue
			}
			branch.Name, branch.Remote = name, &remoteName
		}
		if upstream != "" {
			branch.Ahead, branch.Behind = branchTrackCounts(track)
		}
		status.Branches = append(status.Branches, branch)
	}
	slices.SortFunc(status.Tags, func(a, b gitTag) int { return strings.Compare(a.Ref, b.Ref) })
	for line := range strings.SplitSeq(reflog, "\n") {
		if rest, ok := strings.CutPrefix(line, "checkout: moving from "); ok {
			if from, to, found := strings.Cut(rest, " to "); found {
				for _, name := range []string{to, from} {
					ref := "refs/heads/" + name
					if locals[ref] && (status.Branch == nil || *status.Branch != name) && !slices.Contains(status.RecentBranches, ref) {
						status.RecentBranches = append(status.RecentBranches, ref)
					}
				}
			}
		}
		if len(status.RecentBranches) >= 5 {
			status.RecentBranches = status.RecentBranches[:5]
			break
		}
	}
	return status, ctx.Err()
}

type gitWorkingFile struct {
	Path    string `json:"path"`
	OldPath string `json:"oldPath,omitempty"`
	Index   string `json:"index"`
	Tree    string `json:"tree"`
}

// Porcelain v2 separates paths with NUL bytes, including the source of a rename.
func parseGitWorkingStatus(output string) ([]gitWorkingFile, projectHead) {
	files := []gitWorkingFile{}
	var headers strings.Builder
	conflicted := false
	for output != "" {
		var record string
		record, output, _ = strings.Cut(output, "\x00")
		switch {
		case strings.HasPrefix(record, "# "):
			headers.WriteString(record)
			headers.WriteByte('\n')
		case strings.HasPrefix(record, "? "):
			files = append(files, gitWorkingFile{Path: record[2:], Index: ".", Tree: "?"})
		case strings.HasPrefix(record, "1 "), strings.HasPrefix(record, "2 "), strings.HasPrefix(record, "u "):
			fields, oldPath := 9, ""
			switch record[0] {
			case '2':
				fields = 10
				oldPath, output, _ = strings.Cut(output, "\x00")
			case 'u':
				fields, conflicted = 11, true
			}
			parts := strings.SplitN(record, " ", fields)
			if len(parts) == fields && len(parts[1]) == 2 {
				files = append(files, gitWorkingFile{Path: parts[fields-1], OldPath: oldPath, Index: parts[1][:1], Tree: parts[1][1:]})
			}
		}
	}
	var head projectHead
	parseProjectHead(headers.String(), &head)
	head.Changes, head.conflicted = len(files), conflicted
	return files, head
}

func branchTrackCounts(track string) (*int, *int) {
	if track == "" || track == "gone" {
		return nil, nil
	}
	var ahead, behind int
	for field := range strings.SplitSeq(track, ", ") {
		kind, raw, found := strings.Cut(field, " ")
		if !found {
			continue
		}
		count, _ := strconv.Atoi(raw)
		switch kind {
		case "ahead":
			ahead = count
		case "behind":
			behind = count
		}
	}
	return &ahead, &behind
}

func readGitConflictFiles(ctx context.Context, dir string) ([]string, error) {
	output, err := git.ReadOutput(ctx, dir, maxGitChangeOutput, "ls-files", "--unmerged", "-z")
	files := []string{}
	for field := range strings.SplitSeq(output, "\x00") {
		if _, file, found := strings.Cut(field, "\t"); found && !slices.Contains(files, file) {
			files = append(files, file)
		}
	}
	return files, err
}

func gitOperationStatus(ctx context.Context, dir string) (*string, *bool, string) {
	return readGitOperationStatus(git.Read(ctx, dir, "rev-parse", "--absolute-git-dir"))
}

func readGitOperationStatus(gitDir string) (*string, *bool, string) {
	if gitDir == "" {
		return nil, nil, ""
	}
	if _, err := os.Stat(filepath.Join(gitDir, "MERGE_HEAD")); err == nil {
		return optionalText("merge"), nil, ""
	}
	for _, state := range []struct{ dir, picking string }{{"rebase-merge", ""}, {"rebase-apply", ""},
		{"CHERRY_PICK_HEAD", "cherry-pick"}, {"REVERT_HEAD", "revert"}, {"BISECT_LOG", ""}} {
		if _, err := os.Stat(filepath.Join(gitDir, state.dir)); err == nil {
			rebase := strings.HasPrefix(state.dir, "rebase-")
			return optionalText("other"), &rebase, state.picking
		}
	}
	return nil, nil, ""
}

func (s *Server) gitWorktreeBindings(ctx context.Context, workspaces map[string]bool, directory, ownConversation string) (map[string]bool, string, bool, error) {
	tasks, err := s.db.Tasks(ctx, "")
	if err != nil {
		return nil, "", false, err
	}
	dirKey := worktreePathKey(directory)
	protected, launching := map[string]bool{}, map[string]bool{}
	s.taskWrites.Lock()
	for id := range s.taskOperations {
		launching[id] = true
	}
	s.taskWrites.Unlock()
	paths := map[string]string{}
	keyFor := func(path string) string {
		if key, found := paths[path]; found {
			return key
		}
		key := worktreePathKey(path)
		if !workspaces[key] {
			if checkout := git.CheckoutDirectory(ctx, path); checkout != "" {
				key = worktreePathKey(checkout)
			}
		}
		paths[path] = key
		return key
	}
	var binding string
	var busy bool
	for _, task := range tasks {
		for _, repo := range task.Repos {
			path := repo.Path
			if repo.WorktreePath != nil {
				path = *repo.WorktreePath
			}
			key := keyFor(path)
			if repo.Branch != nil && (workspaces[key] || workspaces[keyFor(repo.Path)]) {
				protected["refs/heads/"+*repo.Branch] = true
			}
			if key == dirKey {
				if repo.WorktreePath != nil && binding == "" {
					binding = task.ID
				}
				busy = busy || launching[task.ID]
			}
		}
	}
	if busy {
		return protected, binding, true, nil
	}
	conversations, err := s.db.WorktreeConversations(ctx)
	if err != nil {
		return nil, "", false, err
	}
	for _, conversation := range conversations {
		_, launching := s.chatLaunching.Load(conversation.ID)
		if conversation.SessionID == nil && !launching {
			continue
		}
		var projectPaths []string
		if json.Unmarshal(conversation.ProjectPaths, &projectPaths) != nil ||
			!slices.ContainsFunc(projectPaths, func(path string) bool { return keyFor(path) == dirKey }) {
			continue
		}
		view := s.conversationView(conversation)
		if launching || view.Starting || view.Chat == nil || conversation.ID != ownConversation && view.Chat.Turn != "idle" {
			return protected, binding, true, nil
		}
	}
	return protected, binding, false, nil
}
