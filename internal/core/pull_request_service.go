package core

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"helico/internal/git"
	"helico/internal/protocol"
)

type pullRequestCheck struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	State       string  `json:"state"`
	URL         *string `json:"url"`
	CompletedAt *int64  `json:"completedAt"`
}

type pullRequestReview struct {
	ID          string `json:"id"`
	Author      string `json:"author"`
	State       string `json:"state"`
	Body        string `json:"body"`
	SubmittedAt int64  `json:"submittedAt"`
}

type pullRequestComment struct {
	ID        string  `json:"id"`
	Author    string  `json:"author"`
	Path      *string `json:"path"`
	Line      *int    `json:"line"`
	Body      string  `json:"body"`
	URL       string  `json:"url"`
	Resolved  *bool   `json:"resolved"`
	CreatedAt int64   `json:"createdAt"`
}

type pullRequestStatus struct {
	State     string               `json:"state"`
	Draft     bool                 `json:"draft"`
	Title     string               `json:"title"`
	HeadSHA   string               `json:"headSha"`
	Base      string               `json:"base"`
	Mergeable string               `json:"mergeable"`
	Checks    []pullRequestCheck   `json:"checks"`
	Reviews   []pullRequestReview  `json:"reviews"`
	Comments  []pullRequestComment `json:"comments"`
	MergedAt  *int64               `json:"mergedAt"`
	UpdatedAt int64                `json:"updatedAt"`
}

type pullRequestLink struct {
	TaskID     string                `json:"taskId"`
	RepoPath   string                `json:"repoPath"`
	Repo       pullRequestRepository `json:"repo"`
	Number     int                   `json:"number"`
	URL        string                `json:"url"`
	HeadBranch string                `json:"headBranch"`
	Base       string                `json:"base"`
	Status     *pullRequestStatus    `json:"status"`
	Problem    *githubPullError      `json:"problem"`
	FetchedAt  *int64                `json:"fetchedAt"`
	Refreshing bool                  `json:"refreshing"`
}

type pullRequestEligibility struct {
	RepoPath     string                 `json:"repoPath"`
	Repo         *pullRequestRepository `json:"repo"`
	HeadBranch   *string                `json:"headBranch"`
	Base         *string                `json:"base"`
	BaseFallback *string                `json:"baseFallback"`
	NeedsPush    bool                   `json:"needsPush"`
	Blocker      *string                `json:"blocker"`
	Existing     *pullRequestLink       `json:"existing"`
	DraftDefault *bool                  `json:"draftDefault,omitempty"`
}

func (s *Server) checkPullRequests(ctx context.Context, task protocol.Task, path string) ([]pullRequestEligibility, error) {
	repos := task.Repos
	if path != "" {
		repo, err := pullRequestTaskRepo(task, path)
		if err != nil {
			return nil, err
		}
		repos = []protocol.TaskRepo{repo}
	}
	result := []pullRequestEligibility{}
	for _, repo := range repos {
		if repo.Reference {
			continue
		}
		checked, err := s.checkPullRequest(ctx, task.ID, repo, "")
		if err != nil {
			return nil, err
		}
		result = append(result, checked)
	}
	return result, nil
}

func (s *Server) checkPullRequest(ctx context.Context, taskID string, project protocol.TaskRepo, baseOverride string) (pullRequestEligibility, error) {
	result := pullRequestEligibility{RepoPath: project.Path}
	blocked := func(reason string) (pullRequestEligibility, error) {
		result.Blocker = &reason
		return result, nil
	}
	if project.WorktreePath == nil {
		return result, protocol.Reject("git-no-worktree", "任务 worktree 不存在，请先开始执行任务。")
	}
	var err error
	result.Existing, err = s.storedPullRequest(ctx, taskID, project.Path)
	if err != nil {
		return result, err
	}
	dir := *project.WorktreePath
	host, found := pullRequestRemote(ctx, dir)
	if !found {
		return blocked("not-github")
	}
	result.Repo = &host
	status, err := s.readGitStatus(ctx, dir)
	if err != nil {
		return result, err
	}
	result.HeadBranch = status.Branch
	if result.HeadBranch == nil {
		return blocked("detached-head")
	}
	result.NeedsPush = status.Head == nil || git.Read(ctx, dir, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+*status.Branch) != *status.Head
	account, err := s.pullRequestHost.choose(ctx, host)
	if err != nil {
		var failure *githubPullError
		if errors.As(err, &failure) && failure.Code == "auth-failed" {
			return blocked("auth")
		}
		return result, rejectGitHubPull(err)
	}
	if *status.Branch == account.DefaultBranch {
		return blocked("head-is-default")
	}
	if result.Existing == nil || result.Existing.Status != nil && result.Existing.Status.State == "closed" {
		result.Existing, err = s.lookupPullRequest(ctx, taskID, project.Path, host, *result.HeadBranch)
		if err != nil {
			return result, rejectGitHubPull(err)
		}
	}
	if result.Existing != nil {
		return blocked("existing-pr")
	}
	var start taskStartPoint
	_ = json.Unmarshal(project.Start, &start)
	base := baseOverride
	config, _ := readProjectConfig(project.Path)
	if config != nil && config.Config.PullRequest != nil {
		defaults := config.Config.PullRequest
		result.DraftDefault = defaults.Draft
		if base == "" && defaults.Base != nil {
			base = *defaults.Base
		}
	}
	if base == "" {
		base = pullRequestBaseFromStart(start)
	}
	if base == "" {
		base = account.DefaultBranch
	}
	result.Base = &base
	if status.Changes > 0 {
		return blocked("dirty")
	}
	if gitFullSHA.MatchString(start.Commit) && git.Read(ctx, dir, "rev-list", "--count", start.Commit+"..HEAD") == "0" {
		return blocked("no-commits")
	}
	if base != account.DefaultBranch {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		found, err := writeRepositoryGit(ctx, dir, "pull-request-branches-failed", "ls-remote", "--heads", "--", "origin", "refs/heads/"+base)
		if err != nil || found == "" {
			result.BaseFallback = &account.DefaultBranch
			return blocked("base-missing")
		}
	}
	return result, nil
}

var pullRequestCommitName = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

func pullRequestBaseFromStart(start taskStartPoint) string {
	ref := strings.TrimPrefix(start.Ref, "origin/")
	if ref == "HEAD" || pullRequestCommitName.MatchString(ref) {
		return ""
	}
	return ref
}

func (s *Server) storedPullRequest(ctx context.Context, taskID, repoPath string) (*pullRequestLink, error) {
	data, err := s.db.PullRequestLink(ctx, taskID, repoPath)
	if err != nil || data == nil {
		return nil, err
	}
	var link pullRequestLink
	if err := json.Unmarshal(data, &link); err != nil {
		return nil, err
	}
	return &link, nil
}

func (s *Server) lookupPullRequest(ctx context.Context, taskID, repoPath string, repo pullRequestRepository, branch string) (*pullRequestLink, error) {
	suppressed, err := s.db.SuppressedPullRequests(ctx, taskID, repoPath)
	if err != nil {
		return nil, err
	}
	pulls, err := s.pullRequestHost.pullsByHead(ctx, repo, branch)
	if err != nil {
		return nil, err
	}
	var chosen *githubPull
	for _, pull := range pulls {
		if pull.Number <= 0 || pull.Head.Ref != branch || pull.State == "closed" && pull.MergedAt == nil ||
			slices.Contains(suppressed, pull.Number) || pull.Head.Repo != nil && !strings.EqualFold(pull.Head.Repo.Owner.Login, repo.Owner) {
			continue
		}
		if chosen == nil || pull.State == "open" {
			chosen = &pull
		}
		if pull.State == "open" {
			break
		}
	}
	if chosen == nil {
		return nil, nil
	}
	link := newPullRequestLink(taskID, repoPath, repo, *chosen)
	if stored, err := s.keepPullRequest(ctx, link, false); err != nil {
		return nil, err
	} else if !stored {
		existing, err := s.storedPullRequest(ctx, taskID, repoPath)
		if existing != nil && existing.Status != nil && existing.Status.State == "closed" {
			existing = nil
		}
		return existing, err
	}
	return &link, nil
}

func newPullRequestLink(taskID, repoPath string, repo pullRequestRepository, pull githubPull) pullRequestLink {
	status := &pullRequestStatus{State: pull.State, Draft: pull.Draft, Title: pull.Title, HeadSHA: pull.Head.SHA, Base: pull.Base.Ref,
		Mergeable: "unknown", Checks: []pullRequestCheck{}, Reviews: []pullRequestReview{}, Comments: []pullRequestComment{}}
	if pull.Mergeable != nil {
		status.Mergeable = "conflicting"
		if *pull.Mergeable {
			status.Mergeable = "mergeable"
		}
	}
	if at := pull.MergedAt; at != nil {
		status.State = "merged"
		millis := at.UnixMilli()
		status.MergedAt = &millis
	}
	if !pull.UpdatedAt.IsZero() {
		status.UpdatedAt = pull.UpdatedAt.UnixMilli()
	}
	return pullRequestLink{TaskID: taskID, RepoPath: repoPath, Repo: repo, Number: pull.Number, URL: pull.HTMLURL,
		HeadBranch: pull.Head.Ref, Base: pull.Base.Ref, Status: status}
}

func (s *Server) keepPullRequest(ctx context.Context, link pullRequestLink, refresh bool) (bool, error) {
	ok, err := s.db.PutPullRequestLink(ctx, link.TaskID, link.RepoPath, link.Number, encodeJSON(link), refresh)
	if err != nil || !ok {
		return ok, err
	}
	if !refresh {
		s.wakePullRequests()
	}
	return true, s.notifyPullRequests(ctx, link.TaskID)
}

func (s *Server) notifyPullRequests(ctx context.Context, taskID string) error {
	links, err := s.db.PullRequestLinks(ctx, taskID)
	if err == nil {
		s.broadcast("pullRequests.changed", map[string]any{"taskId": taskID, "links": links})
	}
	return err
}

func (s *Server) createPullRequest(ctx context.Context, task protocol.Task, path string, raw json.RawMessage) (pullRequestLink, error) {
	var fields pullRequestCreateFields
	if json.Unmarshal(raw, &fields) != nil {
		return pullRequestLink{}, invalid("invalid pull request")
	}
	project, err := pullRequestTaskRepo(task, path)
	if err != nil {
		return pullRequestLink{}, err
	}
	return s.openPullRequest(ctx, task, project, fields, "")
}

type pullRequestCreateFields struct {
	Title, Body, Base, From string
	Draft                   *bool
}

func (s *Server) openPullRequest(ctx context.Context, task protocol.Task, project protocol.TaskRepo, fields pullRequestCreateFields, ownConversation string) (pullRequestLink, error) {
	fields.Title, fields.Base = strings.TrimSpace(fields.Title), strings.TrimSpace(fields.Base)
	if fields.Title == "" || textLength(fields.Title) > 256 || fields.Base == "" || textLength(fields.Base) > 500 ||
		fields.From == "" || textLength(fields.From) > 500 || fields.Draft == nil || textLength(fields.Body) > 65536 {
		return pullRequestLink{}, invalid("invalid pull request")
	}
	eligible, err := s.checkPullRequest(ctx, task.ID, project, fields.Base)
	if err != nil {
		return pullRequestLink{}, err
	}
	if eligible.Existing != nil && eligible.Blocker != nil && *eligible.Blocker == "existing-pr" {
		return *eligible.Existing, nil
	}
	if eligible.Blocker != nil {
		reason := "pull-request-" + *eligible.Blocker
		return pullRequestLink{}, protocol.Reject(reason, reason)
	}
	if eligible.Repo == nil || eligible.HeadBranch == nil || eligible.Base == nil {
		return pullRequestLink{}, protocol.Reject("pull-request-not-github", "pull-request-not-github")
	}
	if *eligible.HeadBranch != fields.From {
		return pullRequestLink{}, protocol.Reject("git-branch-changed", "当前分支已经是 "+*eligible.HeadBranch+"，不是对话框里的 "+fields.From+"。请刷新后再试。")
	}
	if eligible.NeedsPush {
		target := gitTarget{Kind: "task", ID: task.ID, Project: project.Path}
		origin := "origin"
		if _, err := s.executeGitFor(ctx, target, gitAction{Kind: "push", From: &fields.From, Remote: &origin, Name: fields.From}, ownConversation); err != nil {
			return pullRequestLink{}, err
		}
	}
	repo := *eligible.Repo
	body := map[string]any{"title": fields.Title, "body": fields.Body, "head": fields.From, "base": *eligible.Base, "draft": *fields.Draft}
	var pull githubPull
	err = s.pullRequestHost.call(ctx, repo, "POST", "/pulls", body, &pull)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "already exists") {
			link, lookupErr := s.lookupPullRequest(ctx, task.ID, project.Path, repo, fields.From)
			if lookupErr != nil {
				return pullRequestLink{}, rejectGitHubPull(lookupErr)
			}
			if link != nil {
				return *link, nil
			}
			hidden, _ := s.db.SuppressedPullRequests(ctx, task.ID, project.Path)
			pulls, _ := s.pullRequestHost.pullsByHead(ctx, repo, fields.From)
			for _, pull := range pulls {
				if pull.State == "open" && slices.Contains(hidden, pull.Number) {
					return pullRequestLink{}, protocol.Reject("pull-request-cut-loose-open", pull.HTMLURL)
				}
			}
		}
		return pullRequestLink{}, rejectGitHubPull(err)
	}
	if pull.Number <= 0 || pull.Head.Ref == "" || pull.Base.Ref == "" || pull.State != "open" {
		return pullRequestLink{}, protocol.Reject("pull-request-request-failed", "GitHub 回应格式无效。")
	}
	link := newPullRequestLink(task.ID, project.Path, repo, pull)
	now := time.Now().UnixMilli()
	link.FetchedAt = &now
	if stored, err := s.keepPullRequest(ctx, link, false); err != nil {
		return pullRequestLink{}, err
	} else if !stored {
		existing, err := s.storedPullRequest(ctx, task.ID, project.Path)
		if err != nil {
			return pullRequestLink{}, err
		}
		if existing != nil && existing.Number == link.Number {
			return *existing, nil
		}
		return pullRequestLink{}, protocol.Reject("pull-request-cut-loose-open", pull.HTMLURL)
	}
	return link, nil
}
