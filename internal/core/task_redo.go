package core

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"helico/internal/fileops"
	"helico/internal/git"
	"helico/internal/protocol"
)

type taskAttempt struct {
	Reason   *string         `json:"reason"`
	Branches []attemptBranch `json:"branches"`
	At       int64           `json:"at"`
}

type attemptBranch struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
}

type redoCheckout struct {
	Index    int
	Top      string
	Dir      string
	Branch   string
	Recorded taskStartPoint `json:"-"`
	Start    taskStartPoint
	Previous string
	Kept     string
}

func (s *Server) redoTask(ctx context.Context, task protocol.Task, raw json.RawMessage) (protocol.Task, error) {
	reason, err := optionalTaskReason(raw)
	if err != nil {
		return task, err
	}
	if task.Status != protocol.Review && task.Status != protocol.Done {
		return task, protocol.Reject("not-done", "not-done")
	}
	if task.SquadID != nil {
		if err := s.cancelSquadTask(ctx, task.ID); err != nil {
			return task, err
		}
	}
	var attempts []json.RawMessage
	if err := json.Unmarshal(task.Attempts, &attempts); err != nil {
		return task, err
	}
	dependencies, err := s.taskDependencies(ctx, task.DependsOn)
	if err != nil {
		return task, err
	}
	checkouts, err := redoCheckouts(ctx, task, dependencies, time.Now().UnixMilli())
	if err != nil {
		return task, err
	}
	if err := s.stopTaskConversation(ctx, task); err != nil {
		return task, err
	}

	repos := slices.Clone(task.Repos)
	attempt := taskAttempt{Reason: reason, Branches: []attemptBranch{}}
	for i := range checkouts {
		checkout := &checkouts[i]
		if err := checkout.prepare(ctx, len(attempts)+1); err != nil {
			return task, err
		}
		repo := &repos[checkout.Index]
		repo.Start = json.RawMessage("null")
		if checkout.Dir != "" {
			repo.Start = encodeJSON(checkout.Start)
		}
		if checkout.Kept != "" {
			attempt.Branches = append(attempt.Branches, attemptBranch{Path: repo.Path, Branch: checkout.Kept})
		}
	}
	attempt.At = time.Now().UnixMilli()
	journal := taskRedoJournal{TaskID: task.ID, Number: len(attempts) + 1, Attempt: attempt, Checkouts: checkouts}
	if err := s.writeTaskRedo(journal); err != nil {
		return task, err
	}
	for _, checkout := range checkouts {
		if err := checkout.apply(ctx); err != nil {
			return task, s.undoTaskRedo(ctx, journal, err)
		}
	}
	saved, err := s.db.SaveTask(ctx, task.ID, false, func(current *protocol.Task, _ func(string) (protocol.Task, error)) error {
		current.Status, current.Repos = protocol.Pending, repos
		current.Plan, current.AwaitingInput = json.RawMessage("null"), false
		current.Attempts = encodeJSON(append(attempts, encodeJSON(attempt)))
		return nil
	})
	if err != nil {
		return task, s.undoTaskRedo(ctx, journal, err)
	}
	s.removeTaskRedo(journal.TaskID)
	s.taskChanged(saved)
	return saved, nil
}

func redoCheckouts(ctx context.Context, task protocol.Task, dependencies []protocol.Task, at int64) ([]redoCheckout, error) {
	stacked := dependencyBranches(ctx, dependencies)
	checkouts := []redoCheckout{}
	for index, repo := range task.Repos {
		if repo.Branch == nil || repo.Reference {
			continue
		}
		top := git.Root(ctx, repo.Path)
		if top == "" {
			continue
		}
		checkout := redoCheckout{Index: index, Top: top, Branch: *repo.Branch}
		_ = json.Unmarshal(repo.Start, &checkout.Recorded)
		if repo.WorktreePath != nil && fileops.IsDirectory(*repo.WorktreePath) {
			checkout.Dir = *repo.WorktreePath
			ref := git.Read(ctx, checkout.Dir, "symbolic-ref", "--quiet", "HEAD")
			if fileops.SameDirectory(top, checkout.Dir) || !linkedCheckout(ctx, top, checkout.Dir) || ref != "refs/heads/"+checkout.Branch {
				return nil, protocol.Reject("worktree-failed", "not the task worktree: "+checkout.Dir)
			}
			start, _, err := resolveTaskStart(ctx, top, repo.StartRef, stacked.only(top), at)
			if err != nil {
				return nil, err
			}
			checkout.Start = start
		}
		checkouts = append(checkouts, checkout)
	}
	return checkouts, ctx.Err()
}

func (checkout *redoCheckout) prepare(ctx context.Context, attempt int) error {
	ref := "refs/heads/" + checkout.Branch
	if checkout.Dir != "" {
		if git.Read(ctx, checkout.Dir, "symbolic-ref", "--quiet", "HEAD") != ref {
			return protocol.Reject("worktree-failed", "the task branch changed: "+checkout.Dir)
		}
		if err := checkout.keepDirtyFiles(ctx, attempt); err != nil {
			return err
		}
	}
	checkout.Previous = git.Commit(ctx, checkout.Top, ref)
	if err := ctx.Err(); err != nil {
		return err
	}
	if checkout.Dir != "" && checkout.Previous == "" {
		return protocol.Reject("worktree-failed", "the task branch has no commit: "+ref)
	}
	if checkout.Previous != "" && checkout.Previous != checkout.Recorded.Commit {
		name := fmt.Sprintf("%s-try%d", checkout.Branch, attempt)
		checkout.Kept = name
		for count := 2; git.HasCommit(ctx, checkout.Top, "refs/heads/"+checkout.Kept); count++ {
			checkout.Kept = fmt.Sprintf("%s-%d", name, count)
		}
	}
	return ctx.Err()
}

func (checkout redoCheckout) apply(ctx context.Context) error {
	if checkout.Kept == "" && checkout.Dir == "" {
		return nil
	}
	ref := "refs/heads/" + checkout.Branch
	if git.Commit(ctx, checkout.Top, ref) != checkout.Previous ||
		(checkout.Dir != "" && git.Read(ctx, checkout.Dir, "symbolic-ref", "--quiet", "HEAD") != ref) {
		return protocol.Reject("worktree-failed", "the task branch changed: "+ref)
	}
	if checkout.Kept != "" {
		if err := worktreeGit(ctx, checkout.Top, "branch", "-m", "--", checkout.Branch, checkout.Kept); err != nil {
			return err
		}
	}
	if checkout.Dir != "" {
		return checkout.reset(ctx, checkout.Start.Commit)
	}
	return nil
}

func (checkout redoCheckout) keepDirtyFiles(ctx context.Context, attempt int) error {
	status, err := git.ReadOutput(ctx, checkout.Dir, maxGitChangeOutput, "status", "--porcelain")
	if err != nil {
		return err
	}
	if status == "" {
		return nil
	}
	if err := worktreeGit(ctx, checkout.Dir, "add", "-A"); err != nil {
		return err
	}
	args := []string{"-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false"}
	if git.Read(ctx, checkout.Dir, "config", "user.name") == "" || git.Read(ctx, checkout.Dir, "config", "user.email") == "" {
		args = append(args, "-c", "user.name=helico", "-c", "user.email=helico@localhost")
	}
	return worktreeGit(ctx, checkout.Dir, append(args, "commit", "--quiet", "--no-verify", "-m",
		fmt.Sprintf("helico：第 %d 次尝试里没提交的改动", attempt))...)
}

func (checkout redoCheckout) reset(ctx context.Context, commit string) error {
	return worktreeGit(ctx, checkout.Dir, "-c", "core.hooksPath=/dev/null",
		"checkout", "--quiet", "--no-track", "--no-overwrite-ignore", "-B", checkout.Branch, commit)
}

func (checkout redoCheckout) restore(ctx context.Context) error {
	if checkout.Kept == "" && (checkout.Dir == "" || checkout.Start.Commit == checkout.Previous) {
		return nil
	}
	ref := "refs/heads/" + checkout.Branch
	current := git.Commit(ctx, checkout.Top, ref)
	if err := ctx.Err(); err != nil {
		return err
	}
	kept := ""
	if checkout.Kept != "" {
		kept = git.Commit(ctx, checkout.Top, "refs/heads/"+checkout.Kept)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if kept == "" && current == checkout.Previous {
		return nil
	}
	if checkout.Kept != "" && kept != checkout.Previous {
		return fmt.Errorf("cannot restore %s after its saved branch changed", checkout.Branch)
	}
	if current != "" {
		if checkout.Dir == "" || current != checkout.Start.Commit {
			return fmt.Errorf("cannot restore %s after its branch changed", checkout.Branch)
		}
		head := git.Read(ctx, checkout.Dir, "symbolic-ref", "--quiet", "HEAD")
		if checkout.Kept == "" && head == ref {
			return checkout.reset(ctx, checkout.Previous)
		}
		// An earlier recovery may already have checked out the saved branch.
		if head == ref {
			if err := worktreeGit(ctx, checkout.Dir, "-c", "core.hooksPath=/dev/null",
				"checkout", "--quiet", "--no-overwrite-ignore", checkout.Kept); err != nil {
				return err
			}
		} else if checkout.Kept == "" || head != "refs/heads/"+checkout.Kept {
			return fmt.Errorf("cannot restore %s after its worktree switched branches", checkout.Dir)
		}
		if err := worktreeGit(ctx, checkout.Top, "update-ref", "-d", ref, checkout.Start.Commit); err != nil {
			return err
		}
	}
	if checkout.Kept != "" {
		return worktreeGit(ctx, checkout.Top, "branch", "-m", "--", checkout.Kept, checkout.Branch)
	}
	return fmt.Errorf("cannot restore the missing branch %s", checkout.Branch)
}

func lastTaskAttempt(task protocol.Task) *taskAttempt {
	var attempts []json.RawMessage
	if json.Unmarshal(task.Attempts, &attempts) != nil || len(attempts) == 0 {
		return nil
	}
	var last *taskAttempt
	if json.Unmarshal(attempts[len(attempts)-1], &last) != nil {
		return nil
	}
	return last
}

func (s *Server) previousTaskAttempt(ctx context.Context, task protocol.Task) string {
	attempt := lastTaskAttempt(task)
	var text string
	switch {
	case attempt != nil:
		text = "这个任务是从头重做：上一次尝试已放弃"
	case task.DerivedFrom != nil:
		prior, err := s.db.Task(ctx, *task.DerivedFrom)
		if err != nil {
			return ""
		}
		attempt = &taskAttempt{Reason: prior.AbandonReason}
		text = fmt.Sprintf("这个任务是重做：上一次尝试 %.8s「%s」已放弃", prior.ID, prior.Title)
		for _, repo := range prior.Repos {
			if repo.Branch != nil {
				attempt.Branches = append(attempt.Branches, attemptBranch{Branch: *repo.Branch})
			}
		}
	default:
		return ""
	}
	if attempt.Reason != nil && *attempt.Reason != "" {
		text += "，原因是：" + *attempt.Reason
	}
	text += "。"
	if len(attempt.Branches) > 0 {
		names := make([]string, 0, len(attempt.Branches))
		for _, branch := range attempt.Branches {
			names = append(names, branch.Branch)
		}
		text += "它的改动在分支 " + strings.Join(names, "、") + " 上，可以用 git 查看作参考，但不要直接沿用。"
	}
	return text
}
