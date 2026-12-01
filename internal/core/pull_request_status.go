package core

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"golang.org/x/sync/errgroup"

	"helico/internal/protocol"
)

func (s *Server) refreshPullRequests(ctx context.Context, taskID, path string) ([]*pullRequestLink, error) {
	saved, err := s.db.PullRequestLinks(ctx, taskID)
	if err != nil {
		return nil, err
	}
	links := make([]pullRequestLink, 0, len(saved))
	for _, raw := range saved {
		var link pullRequestLink
		if err := json.Unmarshal(raw, &link); err != nil {
			return nil, err
		}
		if path == "" || path == link.RepoPath {
			links = append(links, link)
		}
	}
	result := make([]*pullRequestLink, len(links))
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for index, link := range links {
		group.Go(func() error {
			var err error
			result[index], err = s.refreshPullRequest(ctx, link)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(result, func(link *pullRequestLink) bool { return link == nil }), nil
}

func (s *Server) refreshPullRequest(ctx context.Context, link pullRequestLink) (*pullRequestLink, error) {
	key := link.TaskID + "\x00" + link.RepoPath + "\x00" + strconv.Itoa(link.Number)
	value, err, _ := s.pullRequestRefreshing.Do(key, func() (any, error) {
		saved, err := s.storedPullRequest(ctx, link.TaskID, link.RepoPath)
		if err != nil || saved == nil || saved.Number != link.Number {
			return (*pullRequestLink)(nil), err
		}
		link = *saved
		link.Refreshing = true
		stored, err := s.keepPullRequest(ctx, link, true)
		if err != nil || !stored {
			return (*pullRequestLink)(nil), err
		}
		fresh, err := s.pullRequestHost.fetchStatus(ctx, link)
		if err != nil {
			var problem *githubPullError
			if !errors.As(err, &problem) {
				problem = &githubPullError{Code: "request-failed", Message: err.Error()}
			}
			fresh = link
			fresh.Problem = problem
		}
		fresh.Refreshing = false
		stored, err = s.keepPullRequest(ctx, fresh, true)
		if err != nil || !stored {
			return (*pullRequestLink)(nil), err
		}
		if fresh.Status != nil && fresh.Status.State == "merged" && (link.Status == nil || link.Status.State != "merged") {
			s.acceptMergedTask(ctx, link.TaskID)
		}
		return &fresh, nil
	})
	if err != nil {
		return nil, err
	}
	return value.(*pullRequestLink), nil
}

func (s *Server) acceptMergedTask(ctx context.Context, taskID string) {
	settings, _, err := loadChatSettings(filepath.Join(s.dataHome, "chat-settings.json"))
	if err != nil || !settings.PullRequestAutoAccept {
		return
	}
	s.taskWrites.Lock()
	defer s.taskWrites.Unlock()
	if s.taskOperations[taskID] != "" {
		return
	}
	task, changed, err := s.db.AcceptMergedTask(ctx, taskID)
	if err == nil && changed {
		s.taskChanged(task)
	}
}

func (s *Server) mergePullRequest(ctx context.Context, taskID, path string, raw json.RawMessage) (*pullRequestLink, error) {
	var fields struct{ Method, ExpectedHeadSHA string }
	if json.Unmarshal(raw, &fields) != nil || len(fields.ExpectedHeadSHA) != 40 || !gitFullSHA.MatchString(fields.ExpectedHeadSHA) ||
		!slices.Contains([]string{"squash", "merge", "rebase"}, fields.Method) {
		return nil, invalid("invalid pull request merge options")
	}
	link, err := s.storedPullRequest(ctx, taskID, path)
	if err != nil {
		return nil, err
	}
	switch {
	case link == nil || link.Status == nil:
		return nil, protocol.Reject("pull-request-not-found", "任务在这个项目里没有 PR，或还没读到它的状态。")
	case link.Status.State != "open":
		return nil, protocol.Reject("pull-request-not-open", "PR 已经合并或关闭了。")
	case link.Status.HeadSHA != fields.ExpectedHeadSHA:
		return nil, protocol.Reject("pull-request-head-moved", "PR 有了新的提交，请刷新后再看。")
	}
	route := "/pulls/" + strconv.Itoa(link.Number) + "/merge"
	request := map[string]string{"merge_method": fields.Method, "sha": fields.ExpectedHeadSHA}
	if err := s.pullRequestHost.call(ctx, link.Repo, "PUT", route, request, nil); err != nil {
		return nil, rejectGitHubPull(err)
	}
	fresh, err := s.refreshPullRequest(ctx, *link)
	if fresh == nil && err == nil {
		return link, nil
	}
	return fresh, err
}

func (h *pullRequestGitHub) fetchStatus(ctx context.Context, previous pullRequestLink) (pullRequestLink, error) {
	repo := previous.Repo
	number := strconv.Itoa(previous.Number)
	base := "/pulls/" + number
	var pull githubPull
	if err := h.call(ctx, repo, "GET", base, nil, &pull); err != nil {
		return previous, err
	}
	if pull.Number != previous.Number || pull.Head.Ref == "" || pull.Base.Ref == "" ||
		(pull.State != "open" && pull.State != "closed") || !gitFullSHA.MatchString(pull.Head.SHA) {
		return previous, &githubPullError{Code: "request-failed", Message: "GitHub 回应格式无效。"}
	}
	next := newPullRequestLink(previous.TaskID, previous.RepoPath, repo, pull)
	status := next.Status
	group, ctx := errgroup.WithContext(ctx)
	group.Go(func() error {
		checks, err := h.checkRuns(ctx, repo, pull.Head.SHA)
		status.Checks = checks
		return err
	})
	group.Go(func() error {
		reviews, err := h.reviews(ctx, repo, base)
		status.Reviews = reviews
		return err
	})
	group.Go(func() error {
		comments, err := h.comments(ctx, repo, base, "/issues/"+number)
		status.Comments = comments
		return err
	})
	if err := group.Wait(); err != nil {
		return previous, err
	}
	now := time.Now().UnixMilli()
	next.FetchedAt = &now
	return next, nil
}

func gitHubMillis(at *time.Time) *int64 {
	if at == nil {
		return nil
	}
	millis := at.UnixMilli()
	return &millis
}

func gitHubUpdatedMillis(at *time.Time) int64 {
	if value := gitHubMillis(at); value != nil {
		return *value
	}
	return 0
}

func gitHubCheckState(status string, conclusion *string) string {
	switch {
	case status == "completed":
		if conclusion != nil && slices.Contains([]string{"success", "skipped", "neutral"}, *conclusion) {
			return *conclusion
		}
		return "failure"
	case slices.Contains([]string{"queued", "pending", "waiting", "requested"}, status):
		return "queued"
	default:
		return "running"
	}
}

func (h *pullRequestGitHub) checkRuns(ctx context.Context, repo pullRequestRepository, sha string) ([]pullRequestCheck, error) {
	path := "/commits/" + sha
	var checks struct {
		Items []struct {
			ID          int64
			Name        string
			Status      string
			Conclusion  *string
			HTMLURL     *string    `json:"html_url"`
			CompletedAt *time.Time `json:"completed_at"`
		} `json:"check_runs"`
	}
	var combined struct {
		Statuses []struct {
			ID        int64
			Context   string
			State     string
			TargetURL *string    `json:"target_url"`
			UpdatedAt *time.Time `json:"updated_at"`
		}
	}
	group, ctx := errgroup.WithContext(ctx)
	group.Go(func() error { return h.call(ctx, repo, "GET", path+"/check-runs?per_page=100", nil, &checks) })
	group.Go(func() error { return h.call(ctx, repo, "GET", path+"/status?per_page=100", nil, &combined) })
	if err := group.Wait(); err != nil {
		return nil, err
	}
	result := make([]pullRequestCheck, 0, len(checks.Items)+len(combined.Statuses))
	for _, item := range checks.Items {
		result = append(result, pullRequestCheck{ID: "run:" + strconv.FormatInt(item.ID, 10), Name: item.Name,
			State: gitHubCheckState(item.Status, item.Conclusion), URL: item.HTMLURL, CompletedAt: gitHubMillis(item.CompletedAt)})
	}
	for _, item := range combined.Statuses {
		state, at := "failure", gitHubMillis(item.UpdatedAt)
		switch item.State {
		case "success":
			state = "success"
		case "pending":
			state, at = "running", nil
		}
		result = append(result, pullRequestCheck{ID: "status:" + strconv.FormatInt(item.ID, 10), Name: item.Context,
			State: state, URL: item.TargetURL, CompletedAt: at})
	}
	return result, nil
}

func (h *pullRequestGitHub) reviews(ctx context.Context, repo pullRequestRepository, path string) ([]pullRequestReview, error) {
	var reviews []struct {
		ID          int64
		User        struct{ Login string }
		State, Body string
		SubmittedAt *time.Time `json:"submitted_at"`
	}
	if err := h.call(ctx, repo, "GET", path+"/reviews?per_page=100", nil, &reviews); err != nil {
		return nil, err
	}
	result := []pullRequestReview{}
	for _, review := range reviews {
		var state string
		switch review.State {
		case "APPROVED":
			state = "approved"
		case "CHANGES_REQUESTED":
			state = "changes_requested"
		case "COMMENTED":
			state = "commented"
		default:
			continue
		}
		result = append(result, pullRequestReview{ID: "review:" + strconv.FormatInt(review.ID, 10), Author: review.User.Login,
			State: state, Body: review.Body, SubmittedAt: gitHubUpdatedMillis(review.SubmittedAt)})
	}
	return result, nil
}

type githubPullComment struct {
	ID        int64
	User      struct{ Login string }
	Path      *string
	Line      *int
	Body      string
	HTMLURL   string     `json:"html_url"`
	CreatedAt *time.Time `json:"created_at"`
}

func (h *pullRequestGitHub) comments(ctx context.Context, repo pullRequestRepository, pull, issue string) ([]pullRequestComment, error) {
	var diffComments, issueComments []githubPullComment
	group, ctx := errgroup.WithContext(ctx)
	group.Go(func() error { return h.call(ctx, repo, "GET", pull+"/comments?per_page=100", nil, &diffComments) })
	group.Go(func() error { return h.call(ctx, repo, "GET", issue+"/comments?per_page=100", nil, &issueComments) })
	if err := group.Wait(); err != nil {
		return nil, err
	}
	result := make([]pullRequestComment, 0, len(diffComments)+len(issueComments))
	for _, comment := range diffComments {
		result = append(result, pullRequestComment{ID: "diff:" + strconv.FormatInt(comment.ID, 10), Author: comment.User.Login,
			Path: comment.Path, Line: comment.Line, Body: comment.Body, URL: comment.HTMLURL, CreatedAt: gitHubUpdatedMillis(comment.CreatedAt)})
	}
	for _, comment := range issueComments {
		result = append(result, pullRequestComment{ID: "issue:" + strconv.FormatInt(comment.ID, 10), Author: comment.User.Login,
			Body: comment.Body, URL: comment.HTMLURL, CreatedAt: gitHubUpdatedMillis(comment.CreatedAt)})
	}
	return result, nil
}
