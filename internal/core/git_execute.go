package core

import (
	"context"
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"helico/internal/fileops"
	"helico/internal/git"
	"helico/internal/protocol"
)

type gitAction struct {
	Kind, Ref, Name, SHA, File, Message string
	Remote, From, Method, Upstream      *string
	Checkout, Push, Amend, Force        *bool
	StagedOnly                          *bool
}

type gitResult struct {
	State    string `json:"state"`
	Commit   string `json:"commit,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Upstream string `json:"upstream,omitempty"`
	Incoming *int   `json:"incoming,omitempty"`
	Stash    string `json:"stash,omitempty"`
}

func (s *Server) gitExecuteCall(ctx context.Context, raw json.RawMessage) (gitResult, error) {
	var input struct {
		gitTarget
		Action json.RawMessage
	}
	if json.Unmarshal(raw, &input) != nil {
		return gitResult{}, invalid("expected a Git target and action")
	}
	action, err := parseGitAction(input.Action)
	if err != nil {
		return gitResult{}, err
	}
	return s.executeGit(ctx, input.gitTarget, action)
}

func parseGitAction(raw json.RawMessage) (gitAction, error) {
	var discriminator struct{ Kind string }
	if json.Unmarshal(raw, &discriminator) != nil {
		return gitAction{}, invalid("expected a Git action")
	}
	var fields []string
	switch discriminator.Kind {
	case "create":
		fields = []string{"name", "ref", "checkout"}
	case "tag", "rename":
		fields = []string{"name", "ref"}
	case "switch", "detach", "delete", "merge":
		fields = []string{"ref"}
	case "fetch":
		fields = []string{"remote"}
	case "update":
		fields = []string{"ref", "method"}
	case "push":
		fields = []string{"remote", "name", "from", "force"}
	case "track":
		fields = []string{"ref", "upstream"}
	case "commit":
		fields = []string{"message", "push", "amend", "stagedOnly"}
	case "cherryPick", "revert":
		fields = []string{"sha"}
	case "rebase":
		fields = []string{"ref", "from"}
	case "resolve", "stage", "unstage":
		fields = []string{"file"}
	case "pull", "continue", "abort":
	default:
		return gitAction{}, invalid("unknown Git action")
	}
	var supplied map[string]json.RawMessage
	if json.Unmarshal(raw, &supplied) != nil {
		return gitAction{}, invalid("expected a Git action")
	}
	selected := map[string]json.RawMessage{"kind": supplied["kind"]}
	for _, field := range fields {
		value, ok := supplied[field]
		optional := slices.Contains([]string{"remote", "method", "from", "force", "amend", "stagedOnly"}, field) ||
			field == "name" && discriminator.Kind == "push"
		if !ok && optional {
			continue
		}
		if !ok || string(value) == "null" && field != "upstream" {
			return gitAction{}, invalid("expected Git action " + field)
		}
		selected[field] = value
	}
	var action gitAction
	if json.Unmarshal(encodeJSON(selected), &action) != nil {
		return gitAction{}, invalid("invalid Git action")
	}
	for field, value := range map[string]string{"ref": action.Ref, "name": action.Name, "sha": action.SHA} {
		if _, exists := selected[field]; exists && (value == "" || textLength(value) > 500) {
			return gitAction{}, invalid("invalid Git action " + field)
		}
	}
	for _, ref := range []*string{action.From, action.Upstream} {
		if ref != nil && (*ref == "" || textLength(*ref) > 500) {
			return gitAction{}, invalid("invalid Git action ref")
		}
	}
	action.Message = strings.TrimSpace(action.Message)
	if action.Kind == "commit" && (action.Message == "" || textLength(action.Message) > 10000) ||
		slices.Contains([]string{"resolve", "stage", "unstage"}, action.Kind) && action.File == "" ||
		action.Method != nil && *action.Method != "merge" && *action.Method != "rebase" {
		return gitAction{}, invalid("invalid Git action")
	}
	return action, nil
}

func (s *Server) executeGit(ctx context.Context, target gitTarget, action gitAction) (gitResult, error) {
	return s.executeGitFor(ctx, target, action, "")
}

func (s *Server) executeGitFor(ctx context.Context, target gitTarget, action gitAction, ownConversation string) (gitResult, error) {
	dir, err := s.gitDirectory(ctx, target)
	if err != nil {
		return gitResult{}, err
	}
	paths := git.InspectCheckout(ctx, dir)
	key := paths.Key
	if key == "" {
		return gitResult{}, protocol.Reject("repo-not-git", "repo-not-git")
	}
	release, err := s.lockGitWrites([]string{key}, []string{worktreePathKey(paths.Directory)})
	if err != nil {
		return gitResult{}, err
	}
	defer release()
	status, err := s.readGitStatusFor(ctx, dir, paths, ownConversation)
	if err != nil {
		return gitResult{}, err
	}
	if err := checkGitAction(target.Kind, status, action); err != nil {
		return gitResult{}, err
	}
	if err := s.checkGitTaskBranch(ctx, target, status, action); err != nil {
		return gitResult{}, err
	}
	if status.Operation == nil {
		if err := clearGitDirectRebase(ctx, dir); err != nil {
			return gitResult{}, err
		}
	}
	result, err := s.performGitAction(ctx, dir, key, status, action)
	if err != nil {
		return result, err
	}
	resetStart := action.Kind == "switch" || action.Kind == "detach" || action.Kind == "create" && isTrue(action.Checkout)
	if resetStart || slices.Contains([]string{"merge", "rebase", "pull", "continue", "abort", "resolve"}, action.Kind) ||
		(action.Kind == "update" || action.Kind == "rename") && action.Ref == gitCurrentRef(status) {
		saveCtx, cancel := context.WithTimeout(s.ctx, 25*time.Second)
		defer cancel()
		err = s.recordGitCheckoutChange(saveCtx, dir, status.Directory, resetStart)
	}
	return result, err
}

func isTrue(value *bool) bool {
	return value != nil && *value
}

func gitCurrentRef(status gitStatus) string {
	if status.Branch == nil {
		return ""
	}
	return "refs/heads/" + *status.Branch
}

func gitBranchAt(status gitStatus, ref string) (gitBranch, bool) {
	index := slices.IndexFunc(status.Branches, func(branch gitBranch) bool { return branch.Ref == ref })
	if index < 0 {
		return gitBranch{}, false
	}
	return status.Branches[index], true
}

func checkGitAction(kind string, status gitStatus, action gitAction) error {
	task := kind == "task" || status.TaskID != ""
	current, _ := gitBranchAt(status, gitCurrentRef(status))
	finish := slices.Contains([]string{"resolve", "continue", "abort"}, action.Kind)
	var reason string
	switch {
	case status.agentBusy:
		reason = "chat-busy"
	case task && (action.Kind == "switch" || action.Kind == "detach" || action.Kind == "create" && isTrue(action.Checkout)):
		reason = "task-conversation"
	case action.Kind == "rebase" && (task || current.Protected):
		reason = "git-protected"
	case isTrue(status.ReadOnly):
		reason = "git-read-only"
	case action.Kind == "rebase" && action.From != nil && !sameText(action.From, status.Branch):
		reason = "git-branch-changed"
	case status.Operation != nil && !finish:
		reason = "git-in-progress"
	case finish && (status.Operation == nil || *status.Operation != "merge" && !isTrue(status.Rebase) && status.Picking == ""):
		reason = "git-in-progress"
	case status.Changes > 0 && slices.Contains([]string{"switch", "detach", "pull", "merge", "rebase", "cherryPick", "revert"}, action.Kind):
		reason = "uncommitted-changes"
	case status.Branch == nil && slices.Contains([]string{"commit", "push", "pull", "merge", "rebase", "cherryPick", "revert"}, action.Kind):
		reason = "git-no-branch"
	default:
		return nil
	}
	return protocol.Reject(reason, reason)
}

func (s *Server) checkGitTaskBranch(ctx context.Context, target gitTarget, status gitStatus, action gitAction) error {
	id := status.TaskID
	if target.Kind == "task" {
		id = target.ID
	}
	if id == "" {
		return nil
	}
	task, err := s.db.Task(ctx, id)
	if err != nil {
		return err
	}
	for _, repo := range task.Repos {
		if repo.WorktreePath == nil || repo.Branch == nil || !fileops.SameDirectory(*repo.WorktreePath, status.Directory) {
			continue
		}
		if !sameText(status.Branch, repo.Branch) &&
			!(isTrue(status.Rebase) && slices.Contains([]string{"resolve", "continue", "abort"}, action.Kind)) {
			return protocol.Reject("git-task-branch", "worktree 的实际分支与任务绑定不符，请先在终端修复。")
		}
		return nil
	}
	return nil
}

func writeRepositoryGit(ctx context.Context, dir, reason string, args ...string) (string, error) {
	output, message, err := git.Write(ctx, dir, args...)
	if err != nil {
		if message == "" {
			message = "Git 操作失败或超时，请刷新检查仓库状态。"
		}
		return "", protocol.Reject(reason, message)
	}
	return output, nil
}

func writeGitAction(ctx context.Context, dir string, args ...string) error {
	_, err := writeRepositoryGit(ctx, dir, "git-operation-failed", args...)
	return err
}

func validateGitBranchName(ctx context.Context, dir, name string) error {
	if !strings.HasPrefix(name, "-") {
		if output, err := writeRepositoryGit(ctx, dir, "invalid-branch-name", "check-ref-format", "--branch", name); err == nil && output == name {
			return nil
		}
	}
	return protocol.Reject("invalid-branch-name", "invalid-branch-name")
}

func checkGitRemote(status gitStatus, remote string) error {
	if !slices.Contains(status.Remotes, remote) || strings.HasPrefix(remote, "-") {
		return protocol.Reject("git-no-remote", "请选择已配置的 remote。")
	}
	return nil
}

func (s *Server) performGitAction(ctx context.Context, dir, key string, status gitStatus, action gitAction) (gitResult, error) {
	done := gitResult{State: "done"}
	switch action.Kind {
	case "create":
		if err := validateGitBranchName(ctx, dir, action.Name); err != nil {
			return gitResult{}, err
		}
		sha, err := resolveGitCommit(ctx, dir, action.Ref)
		if err != nil {
			return gitResult{}, err
		}
		args := []string{"branch"}
		if isTrue(action.Checkout) {
			args = []string{"switch"}
		}
		if strings.HasPrefix(action.Ref, "refs/remotes/") {
			args = append(args, "--track")
			sha = action.Ref
		}
		if isTrue(action.Checkout) {
			args = append(args, "-c")
		}
		done.Branch = action.Name
		return done, writeGitAction(ctx, dir, append(args, action.Name, sha)...)
	case "tag":
		if action.Name == "" || strings.HasPrefix(action.Name, "-") ||
			writeGitAction(ctx, dir, "check-ref-format", "refs/tags/"+action.Name) != nil {
			return gitResult{}, protocol.Reject("invalid-tag-name", "invalid-tag-name")
		}
		sha, err := resolveGitCommit(ctx, dir, action.Ref)
		if err != nil {
			return gitResult{}, err
		}
		return done, writeGitAction(ctx, dir, "tag", action.Name, sha)
	case "detach":
		sha, err := resolveGitCommit(ctx, dir, action.Ref)
		if err != nil {
			return gitResult{}, err
		}
		return done, writeGitAction(ctx, dir, "switch", "--detach", sha)
	case "switch", "rename", "delete":
		return s.changeGitBranch(ctx, dir, key, status, action)
	case "fetch":
		if action.Remote == nil || *action.Remote == "" {
			return done, writeGitAction(ctx, dir, "fetch", "--all")
		}
		if err := checkGitRemote(status, *action.Remote); err != nil {
			return gitResult{}, err
		}
		return done, writeGitAction(ctx, dir, "fetch", *action.Remote)
	case "pull":
		branch, _ := gitBranchAt(status, gitCurrentRef(status))
		remote, name, tracked := gitTrackingBranch(branch)
		if !tracked {
			return gitResult{}, protocol.Reject("git-no-upstream", "当前分支没有 upstream，请先推送并建立跟踪。")
		}
		if err := checkGitRemote(status, remote); err != nil {
			return gitResult{}, err
		}
		return done, writeGitAction(ctx, dir, "pull", "--ff-only", "--", remote, name)
	case "push":
		return pushGitBranch(ctx, dir, status, action)
	case "track":
		return trackGitBranch(ctx, dir, status, action)
	case "update":
		return updateGitBranch(ctx, dir, status, action)
	case "commit":
		return commitGitChanges(ctx, dir, status, action)
	case "stage", "unstage":
		return done, changeGitIndex(ctx, status, action)
	case "merge":
		if _, err := resolveGitCommit(ctx, dir, action.Ref); err != nil {
			return gitResult{}, err
		}
		err := writeGitAction(ctx, dir, "merge", "--no-edit", action.Ref)
		if err != nil && gitHasConflicts(ctx, dir) {
			return gitResult{State: "conflicts"}, nil
		}
		return done, err
	case "rebase":
		return rebaseGitBranch(ctx, dir, action.Ref)
	case "cherryPick", "revert":
		return pickGitCommit(ctx, dir, action)
	case "resolve":
		if !slices.Contains(status.Conflicts, action.File) {
			return gitResult{}, protocol.Reject("file-not-changed", "文件不在当前冲突列表中。")
		}
		return done, writeGitAction(ctx, status.Directory, "--literal-pathspecs", "add", "--", action.File)
	case "continue", "abort":
		return settleGitOperation(ctx, dir, status, action.Kind)
	}
	return gitResult{}, invalid("unknown Git action")
}

func changeGitIndex(ctx context.Context, status gitStatus, action gitAction) error {
	staging := action.Kind == "stage"
	for _, entry := range status.Files {
		if entry.Path != action.File || slices.Contains(status.Conflicts, entry.Path) {
			continue
		}
		code := entry.Index
		args := []string{"--literal-pathspecs", "reset", "-q", "HEAD", "--"}
		if staging {
			code = entry.Tree
			args = []string{"--literal-pathspecs", "add", "-A", "--"}
		} else if status.Head == nil {
			args = []string{"--literal-pathspecs", "rm", "--cached", "-f", "--"}
		}
		if code == "." {
			break
		}
		if code == "R" && entry.OldPath != "" {
			args = append(args, entry.OldPath)
		}
		return writeGitAction(ctx, status.Directory, append(args, entry.Path)...)
	}
	return protocol.Reject("file-not-changed", "文件不在当前更改列表中。")
}

func (s *Server) changeGitBranch(ctx context.Context, dir, key string, status gitStatus, action gitAction) (gitResult, error) {
	branch, found := gitBranchAt(status, action.Ref)
	if !found {
		return gitResult{}, protocol.Reject("branch-not-found", "branch-not-found")
	}
	if err := validateGitBranchName(ctx, dir, branch.Name); err != nil {
		return gitResult{}, err
	}
	heldElsewhere := branch.Worktree != nil && !fileops.SameDirectory(*branch.Worktree, status.Directory)
	if action.Kind == "switch" {
		args := []string{"switch", branch.Name}
		if heldElsewhere {
			return gitResult{}, protocol.Reject("branch-elsewhere", "branch-elsewhere")
		}
		if branch.Remote != nil {
			if local, exists := gitBranchAt(status, "refs/heads/"+branch.Name); exists {
				if local.Worktree != nil && !fileops.SameDirectory(*local.Worktree, status.Directory) {
					return gitResult{}, protocol.Reject("branch-elsewhere", "branch-elsewhere")
				}
				if local.Upstream == nil || *local.Upstream != branch.Ref {
					return gitResult{}, protocol.Reject("git-tracking-conflict", "同名本地分支跟踪不同目标，请从远端分支新建其他名称的分支。")
				}
			} else {
				args = []string{"switch", "--track", "-c", branch.Name, branch.Ref}
			}
		}
		return gitResult{State: "done", Branch: branch.Name}, writeGitAction(ctx, dir, args...)
	}
	if branch.Protected {
		return gitResult{}, protocol.Reject("git-protected", "任务绑定的分支不能重命名或删除。")
	}
	if heldElsewhere || branch.Worktree != nil && action.Kind == "delete" {
		return gitResult{}, protocol.Reject("branch-elsewhere", "分支正在被 worktree 使用。")
	}
	if action.Kind == "rename" {
		if branch.Remote != nil {
			return gitResult{}, protocol.Reject("git-operation-failed", "只支持重命名本地分支。")
		}
		if err := validateGitBranchName(ctx, dir, action.Name); err != nil {
			return gitResult{}, err
		}
		if err := writeGitAction(ctx, dir, "branch", "-m", branch.Name, action.Name); err != nil {
			return gitResult{}, err
		}
		saveCtx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
		defer cancel()
		err := s.db.RenameGitFavorite(saveCtx, key, branch.Ref, "refs/heads/"+action.Name)
		return gitResult{State: "done", Branch: action.Name}, err
	}
	if branch.Remote == nil {
		if err := writeGitAction(ctx, dir, "branch", "-d", branch.Name); err != nil {
			return gitResult{}, err
		}
	} else {
		if err := checkGitRemote(status, *branch.Remote); err != nil {
			return gitResult{}, err
		}
		if err := writeGitAction(ctx, dir, "push", "--delete", *branch.Remote, branch.Name); err != nil {
			return gitResult{}, err
		}
		if git.HasCommit(ctx, dir, branch.Ref) {
			if err := writeGitAction(ctx, dir, "update-ref", "-d", branch.Ref, branch.SHA); err != nil {
				return gitResult{}, err
			}
		}
	}
	saveCtx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	return gitResult{State: "done"}, s.db.SetGitFavorite(saveCtx, key, branch.Ref, false)
}

func commitGitChanges(ctx context.Context, dir string, status gitStatus, action gitAction) (gitResult, error) {
	if !isTrue(action.Amend) && status.Changes == 0 {
		return gitResult{}, protocol.Reject("git-no-changes", "git-no-changes")
	}
	if !isTrue(action.StagedOnly) {
		if _, err := writeRepositoryGit(ctx, dir, "git-commit-failed", "add", "-A"); err != nil {
			return gitResult{}, err
		}
	}
	args := []string{"commit", "-m", action.Message}
	if isTrue(action.Amend) {
		args = append(args, "--amend")
	}
	if _, err := writeRepositoryGit(ctx, dir, "git-commit-failed", args...); err != nil {
		return gitResult{}, err
	}
	commit := git.Read(ctx, dir, "rev-parse", "--short", "HEAD")
	if !isTrue(action.Push) {
		return gitResult{State: "done", Branch: *status.Branch, Commit: commit}, nil
	}
	result, err := pushGitBranch(ctx, dir, status, gitAction{})
	if err != nil {
		return gitResult{}, protocol.Reject("git-push-after-commit-failed", "已提交 "+commit+"，但推送失败，本地提交已保留。"+err.Error())
	}
	result.Commit = commit
	return result, nil
}

func (s *Server) recordGitCheckoutChange(ctx context.Context, dir, checkout string, resetStart bool) error {
	conversations, err := s.db.WorktreeConversations(ctx)
	if err != nil {
		return err
	}
	branch := git.Read(ctx, dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	if branch == "" {
		branch = "分离 HEAD"
	}
	head := ""
	if resetStart {
		head = git.Commit(ctx, dir, "HEAD")
	}
	matches := make(map[string]bool)
	for _, conversation := range conversations {
		var projects []string
		if err := json.Unmarshal(conversation.ProjectPaths, &projects); err != nil {
			continue
		}
		branches, starts := make(map[string]string), make(map[string]string)
		for _, project := range projects {
			if _, known := matches[project]; !known {
				dir := git.CheckoutDirectory(ctx, project)
				matches[project] = dir != "" && fileops.SameDirectory(dir, checkout)
			}
			if matches[project] {
				branches[project] = branch
				if head != "" && conversation.TaskID == nil {
					starts[project] = head
				}
			}
		}
		if len(branches) > 0 {
			if err := s.db.RecordConversationGitChange(ctx, conversation.ID, branches, starts); err != nil {
				return err
			}
			s.broadcastConversation(ctx, conversation.ID)
		}
	}
	return nil
}

func (s *Server) addGitBranchNote(ctx context.Context, id string, input conversationInput) (conversationInput, string, error) {
	branches, record, err := s.db.ConversationGitBranches(ctx, id)
	if err != nil || len(branches) == 0 {
		return input, "", err
	}
	var notes []string
	for _, project := range slices.Sorted(maps.Keys(branches)) {
		notes = append(notes, filepath.Base(project)+" 现在在分支 "+branches[project])
	}
	prefix := "（我切换了分支：" + strings.Join(notes, "；") + "。文件已经变了，需要时请重新读。）\n\n"
	references, err := normalizeChatReferences(input.Text, input.References)
	if err != nil {
		return input, "", err
	}
	input.Text = prefix + input.Text
	input.References = encodeChatReferences(references, textLength(prefix))
	return input, record, nil
}
