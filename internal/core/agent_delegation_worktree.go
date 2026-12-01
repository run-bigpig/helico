package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"helico/internal/fileops"
	"helico/internal/git"
	"helico/internal/protocol"
	"helico/internal/store"
)

type agentCallWorktree struct {
	Source        string                    `json:"source"`
	Dir           string                    `json:"dir"`
	Branch        string                    `json:"branch"`
	Base          string                    `json:"base"`
	Stage         string                    `json:"stage"`
	SetupFailures []string                  `json:"setupFailures"`
	Outcome       *agentCallWorktreeOutcome `json:"outcome"`
	Removed       bool                      `json:"removed"`
}

type agentCallWorktreeOutcome struct {
	Branch  *string `json:"branch"`
	Head    *string `json:"head"`
	Commits *int    `json:"commits"`
	Changes *int    `json:"changes"`
	Error   *string `json:"error"`
}

func (s *Server) agentCallWorktreeSource(ctx context.Context, parent store.Conversation, readOnly bool) (source, top string, err error) {
	if readOnly {
		return "", "", invalid("只读委派不需要独立 worktree")
	}
	var projects, references []string
	_ = json.Unmarshal(parent.ProjectPaths, &projects)
	_ = json.Unmarshal(parent.ReferencePaths, &references)
	projects = slices.DeleteFunc(projects, func(project string) bool {
		return slices.ContainsFunc(references, func(ref string) bool { return fileops.SameDirectory(ref, project) })
	})
	if len(projects) != 1 || git.Root(ctx, projects[0]) == "" {
		return "", "", invalid("worktree 委派需要恰好一个可写的 Git 项目")
	}
	source = projects[0]
	top = git.Root(ctx, source)
	if _, err := committedAgentCallHead(ctx, source); err != nil {
		return "", "", err
	}
	_, err = s.requireTrustedSetups([]workspaceRepo{{top: top}})
	return source, top, err
}

func committedAgentCallHead(ctx context.Context, source string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	head := git.Commit(ctx, source, "HEAD")
	if head == "" {
		return "", protocol.Reject("delegation-dirty", "先提交再创建独立工作区委派")
	}
	changes, err := agentCallWorktreeChanges(ctx, source)
	if err != nil || changes > 0 {
		return "", protocol.Reject("delegation-dirty", "请先处理未提交改动（含未跟踪文件），再创建独立工作区委派")
	}
	return head, nil
}

func agentCallWorktreeChanges(ctx context.Context, dir string) (int, error) {
	out, err := git.Command(ctx, "--no-optional-locks", "-C", dir, "status", "--porcelain=v2", "-z", "--untracked-files=all").Output()
	if err != nil {
		return 0, err
	}
	fields := strings.Split(string(out), "\x00")
	var changes int
	for i := 0; i < len(fields); i++ {
		if fields[i] != "" {
			changes++
			if strings.HasPrefix(fields[i], "2 ") {
				i++
			}
		}
	}
	return changes, nil
}

func (s *Server) prepareAgentCallWorktree(ctx context.Context, parent store.Conversation, call *agentCallRecord) (bool, error) {
	if call.Worktree == nil {
		tree, err := s.layOutAgentCallWorktree(ctx, parent, *call)
		if rejectionReason(err) == "git-busy" {
			return false, s.waitAgentCall(ctx, *call, "writer")
		}
		if err != nil {
			_, saveErr := s.endAgentCall(ctx, *call, "failed", nil, new(discussionFailure(err)))
			return false, saveErr
		}
		call.Worktree = tree
		saved, err := s.saveAgentCall(ctx, *call)
		if err != nil {
			return false, err
		}
		*call = saved
		s.broadcast("worktrees.changed", struct{}{})
	}
	tree := call.Worktree
	if tree.Removed || !fileops.IsDirectory(tree.Dir) {
		_, err := s.endAgentCall(ctx, *call, "failed", nil, new("委派的 worktree 不存在"))
		return false, err
	}
	if tree.Stage != "setup" {
		return true, nil
	}
	if s.agentDelegation.setups[call.ID] != nil {
		return false, nil
	}
	if err := s.ensureAgentCallConversation(ctx, parent, *call); err != nil {
		_, saveErr := s.endAgentCall(ctx, *call, "failed", nil, new(discussionFailure(err)))
		return false, saveErr
	}
	top := git.Root(ctx, tree.Source)
	if top == "" {
		_, err := s.endAgentCall(ctx, *call, "failed", nil, new("来源项目不再是 Git 工作区"))
		return false, err
	}
	setups, err := s.requireTrustedSetups([]workspaceRepo{{top: top}})
	if err != nil {
		_, saveErr := s.endAgentCall(ctx, *call, "failed", nil, new(discussionFailure(err)))
		return false, saveErr
	}
	config, found := setups[top]
	if !found {
		tree.Stage = "ready"
		saved, err := s.saveAgentCall(ctx, *call)
		*call = saved
		return err == nil, err
	}
	// A core restart may leave the previous setup's terminal running in the daemon.
	if err := s.stopAgentCallTerminals(ctx, call.ConversationID); err != nil {
		return false, err
	}
	s.startAgentCallSetup(*call, projectCommandWork{top, tree.Dir, config})
	return false, nil
}

func (s *Server) layOutAgentCallWorktree(ctx context.Context, parent store.Conversation, call agentCallRecord) (*agentCallWorktree, error) {
	source, top, err := s.agentCallWorktreeSource(ctx, parent, call.ReadOnly)
	if err != nil {
		return nil, err
	}
	release, err := s.lockGitDirectories(ctx, []string{source}, true)
	if err != nil {
		return nil, err
	}
	defer release()
	head, err := committedAgentCallHead(ctx, source)
	if err != nil {
		return nil, err
	}
	short := worktreeShortID(call.ConversationID)
	branch := "helico/" + short
	dir := filepath.Join(s.dataHome, "worktrees", short, filepath.Base(top))
	created := !fileops.IsDirectory(dir)
	if created {
		if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
			return nil, err
		}
		args := []string{"--quiet", dir, branch}
		if !git.HasCommit(ctx, top, "refs/heads/"+branch) {
			args = []string{"--quiet", "--no-track", "-b", branch, dir, head}
		}
		if err := addWorktree(ctx, top, dir, args...); err != nil {
			return nil, err
		}
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	if !fileops.SameDirectory(git.Root(ctx, dir), dir) || git.HeadName(ctx, dir) != branch ||
		git.Read(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir") != git.Read(ctx, top, "rev-parse", "--path-format=absolute", "--git-common-dir") {
		return nil, protocol.Reject("worktree-failed", "现有工作区与委派的 Git 项目或分支不匹配")
	}
	if base := git.Read(ctx, dir, "merge-base", "HEAD", head); base != "" {
		head = base
	}
	setups, err := s.requireTrustedSetups([]workspaceRepo{{top: top}})
	if err != nil {
		return nil, err
	}
	stage := "ready"
	if _, found := setups[top]; found {
		stage = "setup"
	}
	return &agentCallWorktree{Source: source, Dir: dir, Branch: branch, Base: head, Stage: stage, SetupFailures: []string{}}, nil
}

func (s *Server) startAgentCallSetup(call agentCallRecord, work projectCommandWork) {
	ctx, cancel := context.WithCancel(s.ctx)
	s.agentDelegation.setups[call.ID] = cancel
	s.agentDelegation.setting.Go(func() {
		defer cancel()
		conn, err := s.sessionDaemon(ctx)
		failures := []string{}
		if err != nil && ctx.Err() == nil {
			failures = append(failures, "setup 没有运行："+discussionFailure(err))
		} else if err == nil {
			failures = s.runProjectWork(ctx, conn, call.ConversationID, "setup", []projectCommandWork{work})
		}
		s.agentDelegation.mu.Lock()
		defer s.agentDelegation.mu.Unlock()
		delete(s.agentDelegation.setups, call.ID)
		if s.ctx.Err() != nil {
			return
		}
		current, err := s.ownedAgentCall(s.ctx, call.ParentID, call.ID)
		if err != nil || current.Worktree == nil {
			return
		}
		current.Worktree.Stage = "ready"
		if ctx.Err() == nil {
			current.Worktree.SetupFailures = failures
		}
		if !current.open() && current.Worktree.Outcome == nil {
			current.Worktree.Outcome = readAgentCallWorktreeOutcome(s.ctx, current.Worktree)
		}
		if _, err := s.saveAgentCall(s.ctx, current); err != nil {
			s.wakeAgentDelegation()
		}
	})
}

func readAgentCallWorktreeOutcome(ctx context.Context, tree *agentCallWorktree) *agentCallWorktreeOutcome {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	outcome := &agentCallWorktreeOutcome{}
	read := func(args ...string) *string {
		out, err := git.Command(ctx, append([]string{"--no-optional-locks", "-C", tree.Dir}, args...)...).Output()
		if err != nil {
			if outcome.Error == nil {
				outcome.Error = new(err.Error())
			}
			return nil
		}
		return optionalText(strings.TrimSpace(string(out)))
	}
	outcome.Branch = read("symbolic-ref", "--short", "-q", "HEAD")
	outcome.Head = read("rev-parse", "--verify", "HEAD")
	if commits := read("rev-list", "--count", tree.Base+"..HEAD"); commits != nil {
		n, err := strconv.Atoi(*commits)
		if err == nil {
			outcome.Commits = &n
		}
	}
	if changes, err := agentCallWorktreeChanges(ctx, tree.Dir); err == nil {
		outcome.Changes = &changes
	} else if outcome.Error == nil {
		outcome.Error = new(err.Error())
	}
	return outcome
}

func describeAgentCallWorktreeOutcome(tree *agentCallWorktree) string {
	outcome := tree.Outcome
	parts := []string{"分支 " + tree.Branch}
	if outcome.Commits != nil {
		parts = append(parts, fmt.Sprintf("%d 个提交", *outcome.Commits))
	}
	if outcome.Changes != nil {
		parts = append(parts, fmt.Sprintf("%d 个未提交文件", *outcome.Changes))
		if *outcome.Changes > 0 {
			parts = append(parts, "合并前保留工作区")
		}
	}
	if outcome.Branch != nil && *outcome.Branch != tree.Branch {
		parts = append(parts, "成员当前分支："+*outcome.Branch)
	}
	if outcome.Error != nil {
		parts = append(parts, "读取工作区时出错："+*outcome.Error)
	}
	return "（worktree 委派：" + strings.Join(parts, "，") + "。合并后请重新运行检查。）"
}
