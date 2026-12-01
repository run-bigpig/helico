package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"helico/internal/fileops"
	"helico/internal/git"
	"helico/internal/protocol"
)

func gitDirectRebaseFile(ctx context.Context, dir string) (string, error) {
	path := git.Read(ctx, dir, "rev-parse", "--path-format=absolute", "--git-path", "helico-direct-rebase")
	if path == "" || !filepath.IsAbs(path) {
		return "", protocol.Reject("git-operation-failed", "无法定位 Git 操作记录。")
	}
	return filepath.Clean(path), nil
}

func clearGitDirectRebase(ctx context.Context, dir string) error {
	path, err := gitDirectRebaseFile(ctx, dir)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func rebaseGitBranch(ctx context.Context, dir, ref string) (gitResult, error) {
	sha, err := resolveGitCommit(ctx, dir, ref)
	if err != nil {
		return gitResult{}, err
	}
	marker, err := gitDirectRebaseFile(ctx, dir)
	if err != nil {
		return gitResult{}, err
	}
	// A direct rebase must never restore a stash left by an earlier branch update.
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		return gitResult{}, err
	}
	err = writeGitAction(ctx, dir, "-c", "rebase.autoStash=false", "-c", "rebase.updateRefs=false", "rebase", sha)
	_, rebasing, _ := gitOperationStatus(ctx, dir)
	if err != nil && isTrue(rebasing) {
		return gitResult{State: "conflicts"}, nil
	}
	if ctx.Err() == nil {
		if removeErr := os.Remove(marker); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) && err == nil {
			err = removeErr
		}
	}
	return gitResult{State: "done"}, err
}

func pickGitCommit(ctx context.Context, dir string, action gitAction) (gitResult, error) {
	sha, err := resolveGitCommit(ctx, dir, action.SHA)
	if err != nil {
		return gitResult{}, err
	}
	parents, err := git.ReadOutput(ctx, dir, 16<<10, "rev-list", "--parents", "-n", "1", sha)
	if err != nil {
		return gitResult{}, err
	}
	args := []string{"cherry-pick"}
	if action.Kind == "revert" {
		args = []string{"revert", "--no-edit"}
	}
	if len(strings.Fields(parents)) > 2 {
		args = append(args, "-m", "1")
	}
	err = writeGitAction(ctx, dir, append(args, sha)...)
	if err != nil {
		if gitHasConflicts(ctx, dir) {
			return gitResult{State: "conflicts"}, nil
		}
		if _, _, picking := gitOperationStatus(ctx, dir); picking != "" {
			_ = writeGitAction(ctx, dir, picking, "--abort")
		}
	}
	return gitResult{State: "done"}, err
}

func gitHasConflicts(ctx context.Context, dir string) bool {
	files, err := readGitConflictFiles(ctx, dir)
	return err == nil && len(files) > 0
}

func gitUpdateStashLabel(branch string) string {
	return "helico-update:" + branch
}

func restoreGitUpdateStash(ctx context.Context, dir, branch string) string {
	if branch == "" || !strings.HasSuffix(git.Read(ctx, dir, "stash", "list", "--max-count=1", "--format=%gs"), ": "+gitUpdateStashLabel(branch)) {
		return ""
	}
	if err := writeGitAction(ctx, dir, "stash", "pop"); err != nil {
		return "kept"
	}
	return "restored"
}

func settleGitOperation(ctx context.Context, dir string, status gitStatus, action string) (gitResult, error) {
	var args []string
	if action == "continue" {
		if len(status.Conflicts) > 0 {
			return gitResult{}, protocol.Reject("git-conflicts", "仍有未解决的冲突文件。")
		}
		args = []string{"commit", "--no-edit"}
		if isTrue(status.Rebase) {
			args = []string{"-c", "core.editor=true", "rebase", "--continue"}
		}
	} else {
		command := "merge"
		if isTrue(status.Rebase) {
			command = "rebase"
		} else if status.Picking != "" {
			command = status.Picking
		}
		args = []string{command, "--abort"}
	}
	if err := writeGitAction(ctx, dir, args...); err != nil {
		if action == "continue" && isTrue(status.Rebase) && gitHasConflicts(ctx, dir) {
			return gitResult{State: "conflicts"}, nil
		}
		return gitResult{}, err
	}
	done := gitResult{State: "done"}
	marker, err := gitDirectRebaseFile(ctx, dir)
	if err != nil {
		return gitResult{}, err
	}
	if err := os.Remove(marker); err == nil {
		return done, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return gitResult{}, err
	}
	branch := git.Read(ctx, dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	done.Stash = restoreGitUpdateStash(ctx, dir, branch)
	return done, nil
}

func updateGitBranch(ctx context.Context, dir string, status gitStatus, action gitAction) (gitResult, error) {
	branch, found := gitBranchAt(status, action.Ref)
	if !found || branch.Remote != nil {
		return gitResult{}, protocol.Reject("branch-not-found", "")
	}
	current := action.Ref == gitCurrentRef(status)
	if !current && branch.Worktree != nil && !fileops.SameDirectory(*branch.Worktree, status.Directory) {
		return gitResult{}, protocol.Reject("branch-elsewhere", "")
	}
	remote, name, tracked := gitTrackingBranch(branch)
	if !tracked {
		return gitResult{}, protocol.Reject("git-no-upstream", "这个分支没有跟踪的远端分支，请先推送并建立跟踪。")
	}
	if err := checkGitRemote(status, remote); err != nil {
		return gitResult{}, err
	}
	upstream := *branch.Upstream
	if err := writeGitAction(ctx, dir, "fetch", remote, "+refs/heads/"+name+":"+upstream); err != nil {
		return gitResult{}, err
	}
	upstreamSHA := git.Commit(ctx, dir, upstream)
	if upstreamSHA == "" {
		return gitResult{}, protocol.Reject("git-no-upstream", "跟踪的远端分支不存在。")
	}
	counts, err := git.ReadOutput(ctx, dir, 128, "rev-list", "--left-right", "--count", branch.SHA+"..."+upstreamSHA)
	if err != nil {
		return gitResult{}, err
	}
	var ahead, behind int
	if _, err := fmt.Sscan(counts, &ahead, &behind); err != nil {
		return gitResult{}, err
	}
	done := gitResult{State: "done", Branch: branch.Name, Incoming: &behind}
	if behind == 0 {
		return done, nil
	}
	if !current {
		if branch.Worktree != nil {
			return gitResult{}, protocol.Reject("branch-elsewhere", "")
		}
		if ahead > 0 {
			return gitResult{}, protocol.Reject("git-update-diverged", branch.Name+" 和远端已分叉，切换到这个分支后再更新。")
		}
		return done, writeGitAction(ctx, dir, "update-ref", "-m", "helico: update "+branch.Name, branch.Ref, upstreamSHA, branch.SHA)
	}
	if ahead > 0 && action.Method == nil {
		return gitResult{}, protocol.Reject("git-update-diverged", branch.Name+" 和远端已分叉，请选择合并或变基。")
	}
	if git.Commit(ctx, dir, "HEAD") != branch.SHA || git.Read(ctx, dir, "symbolic-ref", "--quiet", "HEAD") != branch.Ref {
		return gitResult{}, protocol.Reject("git-branch-changed", "请刷新后再更新。")
	}
	stashed := status.Changes > 0
	if stashed {
		if err := writeGitAction(ctx, dir, "stash", "push", "--include-untracked", "--message", gitUpdateStashLabel(branch.Name)); err != nil {
			return gitResult{}, err
		}
	}
	switch {
	case ahead == 0:
		err = writeGitAction(ctx, dir, "merge", "--ff-only", upstream)
	case action.Method != nil && *action.Method == "rebase":
		err = writeGitAction(ctx, dir, "rebase", upstream)
	default:
		err = writeGitAction(ctx, dir, "merge", "--no-edit", remote+"/"+name)
	}
	if err != nil && gitHasConflicts(ctx, dir) {
		done.State = "conflicts"
		return done, nil
	}
	if stashed {
		done.Stash = restoreGitUpdateStash(ctx, dir, branch.Name)
	}
	return done, err
}
