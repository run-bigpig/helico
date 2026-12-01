package core

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"helico/internal/git"
	"helico/internal/protocol"
)

type gitOutgoing struct {
	Commits []gitCommitEntry `json:"commits"`
	Total   int              `json:"total"`
	IsNew   bool             `json:"isNew"`
}

func gitTrackingBranch(branch gitBranch) (remote, name string, tracked bool) {
	if branch.Upstream == nil {
		return "", "", false
	}
	path, found := strings.CutPrefix(*branch.Upstream, "refs/remotes/")
	if !found {
		return "", "", false
	}
	remote, name, found = strings.Cut(path, "/")
	return remote, name, found && remote != "" && name != ""
}

func (s *Server) gitOutgoingCall(ctx context.Context, raw json.RawMessage) (gitOutgoing, error) {
	input, err := parseGitQueryParams("git.outgoing", raw)
	if err != nil {
		return gitOutgoing{}, err
	}
	dir, err := s.gitDirectory(ctx, input.gitTarget)
	if err != nil {
		return gitOutgoing{}, err
	}
	status, err := s.readGitStatus(ctx, dir)
	if err != nil {
		return gitOutgoing{}, err
	}
	if status.Branch == nil {
		return gitOutgoing{}, protocol.Reject("git-no-branch", "请先检出一个本地分支。")
	}
	if err := checkGitRemote(status, input.Remote); err != nil {
		return gitOutgoing{}, err
	}
	if err := validateGitBranchName(ctx, dir, input.Name); err != nil {
		return gitOutgoing{}, err
	}

	target := "refs/remotes/" + input.Remote + "/" + input.Name
	result := gitOutgoing{IsNew: !git.HasCommit(ctx, dir, target)}
	revisions := []string{gitCurrentRef(status), "^" + target}
	if result.IsNew {
		revisions = []string{gitCurrentRef(status), "--not", "--remotes=" + input.Remote}
	}
	count, err := git.ReadOutput(ctx, dir, 128, append([]string{"rev-list", "--count"}, revisions...)...)
	if err != nil {
		return result, err
	}
	result.Total, err = strconv.Atoi(strings.TrimSpace(count))
	if err != nil {
		return result, err
	}
	result.Commits, err = readGitCommitLog(ctx, dir, revisions, 0, 100)
	return result, err
}

var rejectedGitPush = regexp.MustCompile(`\[rejected\]|\(fetch first\)|\(non-fast-forward\)`)

func pushGitBranch(ctx context.Context, dir string, status gitStatus, action gitAction) (gitResult, error) {
	if status.Branch == nil {
		return gitResult{}, protocol.Reject("git-no-branch", "请先检出一个本地分支。")
	}
	branch := *status.Branch
	if action.From != nil && *action.From != branch {
		return gitResult{}, protocol.Reject("git-branch-changed", "当前分支已经是 "+branch+"，不是对话框里的 "+*action.From+"。请刷新后再推送。")
	}
	local, _ := gitBranchAt(status, gitCurrentRef(status))
	trackedRemote, trackedName, tracked := gitTrackingBranch(local)
	if action.Name == "" && tracked && trackedName != branch {
		return gitResult{}, protocol.Reject("git-push-name-mismatch", branch+" 的上游是 "+trackedRemote+"/"+trackedName+"，名字不同。请在 Git 页的 Push 里确认目标。")
	}
	remote := "origin"
	switch {
	case action.Remote != nil:
		remote = *action.Remote
	case tracked:
		remote = trackedRemote
	case len(status.Remotes) > 0 && !slices.Contains(status.Remotes, "origin"):
		remote = status.Remotes[0]
	}
	if err := checkGitRemote(status, remote); err != nil {
		return gitResult{}, err
	}
	name := action.Name
	if name == "" {
		name = branch
	}
	if err := validateGitBranchName(ctx, dir, name); err != nil {
		return gitResult{}, err
	}
	destination := "refs/heads/" + name
	args := []string{"push"}
	if !tracked {
		args = append(args, "--set-upstream")
	}
	force := isTrue(action.Force)
	if force {
		if lease := git.Commit(ctx, dir, "refs/remotes/"+remote+"/"+name); lease != "" {
			args = append(args, "--force-with-lease="+destination+":"+lease)
		}
	}
	if err := writeGitAction(ctx, dir, append(args, remote, gitCurrentRef(status)+":"+destination)...); err != nil {
		if rejected, ok := errors.AsType[*protocol.RPCError](err); !force && ok && rejectedGitPush.MatchString(rejected.Message) {
			return gitResult{}, protocol.Reject("git-push-rejected", remote+"/"+name+" 有本地没有的提交，需要先并进来再推。")
		}
		return gitResult{}, err
	}
	upstream := remote + "/" + name
	if tracked {
		upstream = trackedRemote + "/" + trackedName
	}
	return gitResult{State: "done", Branch: branch, Upstream: upstream}, nil
}

func trackGitBranch(ctx context.Context, dir string, status gitStatus, action gitAction) (gitResult, error) {
	branch, found := gitBranchAt(status, action.Ref)
	if !found || branch.Remote != nil {
		return gitResult{}, protocol.Reject("branch-not-found", "branch-not-found")
	}
	if err := validateGitBranchName(ctx, dir, branch.Name); err != nil {
		return gitResult{}, err
	}
	result := gitResult{State: "done", Branch: branch.Name}
	if action.Upstream == nil {
		if branch.Upstream != nil {
			return result, writeGitAction(ctx, dir, "branch", "--unset-upstream", branch.Name)
		}
		return result, nil
	}
	target, found := gitBranchAt(status, *action.Upstream)
	if !found || target.Remote == nil {
		return gitResult{}, protocol.Reject("branch-not-found", "只能跟踪已有的远端分支。")
	}
	result.Upstream = *target.Remote + "/" + target.Name
	return result, writeGitAction(ctx, dir, "branch", "--set-upstream-to="+result.Upstream, branch.Name)
}
