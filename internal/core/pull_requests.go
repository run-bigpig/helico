package core

import (
	"context"
	"encoding/json"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"helico/internal/fileops"
	"helico/internal/git"
	"helico/internal/process"
	"helico/internal/protocol"
)

type pullRequestRepository struct {
	Host  string `json:"host"`
	Owner string `json:"owner"`
	Name  string `json:"name"`
}

func (s *Server) pullRequestCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "pullRequests.listAll":
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
		return s.db.PullRequestLinks(ctx, "")
	case "pullRequests.list":
		var issues taskParamIssues
		fields := issues.params(raw)
		if err := issues.err(); err != nil {
			return nil, err
		}
		id := issues.text(fields["taskId"], []any{"taskId"}, 1, 0, false)
		if err := issues.err(); err != nil {
			return nil, err
		}
		task, err := s.db.Task(ctx, *id)
		if err != nil {
			return nil, err
		}
		return s.db.PullRequestLinks(ctx, task.ID)
	}
	if _, err := object(raw); err != nil {
		return nil, invalid("expected pull request parameters")
	}
	var input struct{ TaskID, RepoPath string }
	if json.Unmarshal(raw, &input) != nil || input.TaskID == "" ||
		(method == "pullRequests.unlink" || method == "pullRequests.baseBranches" || method == "pullRequests.create" ||
			method == "pullRequests.merge" || method == "pullRequests.draft" || method == "pullRequests.handoff") && input.RepoPath == "" {
		return nil, invalid("expected a task and repository")
	}
	task, err := s.db.Task(ctx, input.TaskID)
	if err != nil {
		return nil, err
	}
	switch method {
	case "pullRequests.check":
		return s.checkPullRequests(ctx, task, input.RepoPath)
	case "pullRequests.create":
		return s.createPullRequest(ctx, task, input.RepoPath, raw)
	case "pullRequests.draft":
		return s.draftPullRequest(ctx, task, input.RepoPath, raw)
	case "pullRequests.refresh":
		return s.refreshPullRequests(ctx, task.ID, input.RepoPath)
	case "pullRequests.merge":
		return s.mergePullRequest(ctx, task.ID, input.RepoPath, raw)
	case "pullRequests.handoff":
		fields, _ := object(raw)
		return s.performTaskOperation(ctx, task.ID, method, fields)
	case "pullRequests.unlink":
		if err := s.db.UnlinkPullRequest(ctx, task.ID, input.RepoPath); err != nil {
			return nil, err
		}
		return terminalOK, s.notifyPullRequests(ctx, task.ID)
	case "pullRequests.baseBranches":
		repo, err := pullRequestTaskRepo(task, input.RepoPath)
		if err != nil {
			return nil, err
		}
		if repo.WorktreePath == nil {
			return nil, protocol.Reject("git-no-worktree", "git-no-worktree")
		}
		return pullRequestBaseBranches(ctx, *repo.WorktreePath)
	}
	return nil, invalid("unknown pull request method")
}

func pullRequestTaskRepo(task protocol.Task, path string) (protocol.TaskRepo, error) {
	for _, repo := range task.Repos {
		if repo.Reference {
			continue
		}
		if path == "" || fileops.SameDirectory(repo.Path, path) || repo.WorktreePath != nil && fileops.SameDirectory(*repo.WorktreePath, path) {
			return repo, nil
		}
	}
	return protocol.TaskRepo{}, protocol.Reject("repo-not-found", "repo-not-found")
}

var gitHubSCPRemote = regexp.MustCompile(`^[^@/\s]+@([^:/\s]+):([^/]+)/([^/]+)/?$`)
var gitHubSSHRemote = regexp.MustCompile(`^ssh://(?:[^@/\s]+@)?([^:/\s]+)(?::[0-9]+)?/([^/]+)/([^/]+)/?$`)
var gitHubHTTPSRemote = regexp.MustCompile(`(?i)^https?://(?:[^@/\s]+@)?([^:/\s]+)/([^/]+)/([^/]+)/?$`)
var gitHubPROwner = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)
var gitHubPRName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
var gitHubSSHAlias = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,252}$`)

func parsePullRequestRemote(raw string) (repository pullRequestRepository, host string, ssh bool) {
	raw = strings.TrimSpace(raw)
	for _, form := range []struct {
		pattern *regexp.Regexp
		ssh     bool
	}{{gitHubSCPRemote, true}, {gitHubSSHRemote, true}, {gitHubHTTPSRemote, false}} {
		fields := form.pattern.FindStringSubmatch(raw)
		if len(fields) != 4 {
			continue
		}
		name := strings.TrimSuffix(fields[3], ".git")
		if !gitHubPROwner.MatchString(fields[2]) || !gitHubPRName.MatchString(name) || name == "." || name == ".." {
			return pullRequestRepository{}, "", false
		}
		return pullRequestRepository{Host: "github", Owner: fields[2], Name: name}, strings.ToLower(fields[1]), form.ssh
	}
	return pullRequestRepository{}, "", false
}

func gitHubAliasHost(parent context.Context, alias string) string {
	if !gitHubSSHAlias.MatchString(alias) {
		return ""
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "ssh", "-G", alias)
	process.HideConsole(command)
	command.WaitDelay = time.Second
	var out process.LimitedBuffer
	out.Limit = 256 << 10
	command.Stdout = &out
	if err := command.Run(); err != nil || out.Overflow {
		return ""
	}
	for line := range strings.SplitSeq(out.String(), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "hostname" {
			return strings.ToLower(fields[1])
		}
	}
	return ""
}

func pullRequestRemote(ctx context.Context, dir string) (pullRequestRepository, bool) {
	repository, host, ssh := parsePullRequestRemote(git.Read(ctx, dir, "config", "--get", "remote.origin.url"))
	if ssh && host != "github.com" {
		host = gitHubAliasHost(ctx, host)
	}
	return repository, host == "github.com"
}

func pullRequestBaseBranches(parent context.Context, dir string) ([]string, error) {
	if _, ok := pullRequestRemote(parent, dir); !ok {
		return nil, protocol.Reject("pull-request-not-github", "pull-request-not-github")
	}
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	output, err := writeRepositoryGit(ctx, dir, "pull-request-branches-failed", "ls-remote", "--heads", "--", "origin")
	if err != nil {
		return nil, protocol.Reject("pull-request-branches-failed", "无法读取 origin 的分支，请重试。")
	}
	branches := []string{}
	for line := range strings.SplitSeq(output, "\n") {
		if _, ref, found := strings.Cut(line, "\t"); found {
			if branch, ok := strings.CutPrefix(strings.TrimSpace(ref), "refs/heads/"); ok {
				branches = append(branches, branch)
			}
		}
	}
	return branches, nil
}
