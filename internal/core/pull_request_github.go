package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"helico/internal/process"
	"helico/internal/protocol"
	"helico/internal/sources"
)

type githubPullError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	status  int
}

func (e *githubPullError) Error() string { return e.Message }

type githubPullCredential struct{ Login, Token string }

type githubPullAccount struct {
	githubPullCredential
	DefaultBranch string
	expires       time.Time
}

type pullRequestGitHub struct {
	http        *http.Client
	credentials func(context.Context) []githubPullCredential
	mu          sync.Mutex
	accounts    []githubPullCredential
	accountsEnd time.Time
	chosen      map[string]githubPullAccount
	limited     map[string]time.Time
	loading     singleflight.Group
}

func newPullRequestGitHub(service *sources.Service) *pullRequestGitHub {
	return &pullRequestGitHub{
		http: providerHTTPClient,
		credentials: func(ctx context.Context) []githubPullCredential {
			accounts := gitHubCLIAccounts(ctx)
			for _, credential := range service.CredentialsFor(ctx, "github") {
				if token := credential.Payload["token"]; credential.Kind == "token" && validGitHubToken(token) {
					accounts = append(accounts, githubPullCredential{Token: token})
				}
			}
			return accounts
		},
		chosen:  make(map[string]githubPullAccount),
		limited: make(map[string]time.Time),
	}
}

var gitHubTokenPattern = regexp.MustCompile(`^[^\s\x00-\x1f\x7f]+$`)

func validGitHubToken(token string) bool {
	return len(token) <= 16_384 && gitHubTokenPattern.MatchString(token)
}

func runGitHubCLI(parent context.Context, limit int, args ...string) string {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "gh", args...)
	command.Env = append(command.Environ(), "GH_PROMPT_DISABLED=1", "GIT_TERMINAL_PROMPT=0")
	command.WaitDelay = time.Second
	process.HideConsole(command)
	out := process.LimitedBuffer{Limit: limit}
	command.Stdout = &out
	if err := command.Run(); err != nil || out.Overflow {
		return ""
	}
	return strings.TrimSpace(out.String())
}

func gitHubCLIAccounts(parent context.Context) []githubPullCredential {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	run := func(args ...string) string {
		return runGitHubCLI(ctx, 64<<10, args...)
	}
	var status struct {
		Hosts map[string][]struct {
			Login, State string
			Active       bool
		}
	}
	_ = json.Unmarshal([]byte(run("auth", "status", "--hostname", "github.com", "--json", "hosts")), &status)
	entries := status.Hosts["github.com"]
	slices.SortStableFunc(entries, func(a, b struct {
		Login, State string
		Active       bool
	}) int {
		if a.Active == b.Active {
			return 0
		}
		if a.Active {
			return -1
		}
		return 1
	})
	var accounts []githubPullCredential
	for _, entry := range entries {
		if entry.Login == "" || len(entry.Login) > 100 || entry.State != "" && entry.State != "success" {
			continue
		}
		token := run("auth", "token", "--hostname", "github.com", "--user", entry.Login)
		if validGitHubToken(token) {
			accounts = append(accounts, githubPullCredential{entry.Login, token})
		}
	}
	if len(accounts) == 0 {
		if token := run("auth", "token", "--hostname", "github.com"); validGitHubToken(token) {
			accounts = append(accounts, githubPullCredential{Token: token})
		}
	}
	return accounts
}

func (h *pullRequestGitHub) resolve(ctx context.Context) []githubPullCredential {
	h.mu.Lock()
	accounts, fresh := h.accounts, time.Now().Before(h.accountsEnd)
	h.mu.Unlock()
	if fresh {
		return slices.Clone(accounts)
	}
	value, _, _ := h.loading.Do("accounts", func() (any, error) {
		var unique []githubPullCredential
		seen := make(map[string]bool)
		for _, account := range h.credentials(ctx) {
			if validGitHubToken(account.Token) && !seen[account.Token] {
				seen[account.Token] = true
				unique = append(unique, account)
			}
		}
		if ctx.Err() == nil {
			h.mu.Lock()
			h.accounts, h.accountsEnd = unique, time.Now().Add(5*time.Minute)
			h.mu.Unlock()
		}
		return unique, nil
	})
	return slices.Clone(value.([]githubPullCredential))
}

func gitHubRepositoryPath(repo pullRequestRepository) string {
	if repo.Host != "github" || !gitHubPROwner.MatchString(repo.Owner) || !gitHubPRName.MatchString(repo.Name) || repo.Name == "." || repo.Name == ".." {
		return ""
	}
	return "/repos/" + repo.Owner + "/" + repo.Name
}

func (h *pullRequestGitHub) choose(ctx context.Context, repo pullRequestRepository) (githubPullAccount, error) {
	path := gitHubRepositoryPath(repo)
	if path == "" {
		return githubPullAccount{}, &githubPullError{Code: "not-found", Message: "GitHub 上没有这个仓库。"}
	}
	key := strings.ToLower(path)
	h.mu.Lock()
	chosen := h.chosen[key]
	h.mu.Unlock()
	if chosen.Token != "" && time.Now().Before(chosen.expires) {
		return chosen, nil
	}
	value, err, _ := h.loading.Do(key, func() (any, error) {
		accounts := h.resolve(ctx)
		if len(accounts) == 0 {
			return nil, &githubPullError{Code: "auth-failed", Message: "这台电脑上没有 GitHub 凭据：登录 gh，或在 设置 → 集成 → GitHub 登录。"}
		}
		slices.SortStableFunc(accounts, func(a, b githubPullCredential) int {
			first, second := strings.EqualFold(a.Login, repo.Owner), strings.EqualFold(b.Login, repo.Owner)
			if first == second {
				return 0
			}
			if first {
				return -1
			}
			return 1
		})
		var readable githubPullAccount
		var failure error
		for _, credential := range accounts {
			var remote struct {
				DefaultBranch string `json:"default_branch"`
				Permissions   struct{ Push bool }
			}
			err := h.request(ctx, credential.Token, "GET", path, nil, &remote)
			if err == nil && remote.DefaultBranch == "" {
				err = &githubPullError{Code: "request-failed", Message: "GitHub 没有返回默认分支。"}
			}
			if err != nil {
				var github *githubPullError
				if errors.As(err, &github) && github.Code == "rate-limited" {
					return nil, err
				}
				if failure == nil {
					failure = err
				}
				continue
			}
			if readable.Token == "" || remote.Permissions.Push {
				readable = githubPullAccount{githubPullCredential: credential, DefaultBranch: remote.DefaultBranch, expires: time.Now().Add(time.Hour)}
			}
			if remote.Permissions.Push {
				break
			}
		}
		if readable.Token == "" {
			return nil, failure
		}
		h.mu.Lock()
		h.chosen[key] = readable
		h.mu.Unlock()
		return readable, nil
	})
	if err != nil {
		return githubPullAccount{}, err
	}
	return value.(githubPullAccount), nil
}

func (h *pullRequestGitHub) call(ctx context.Context, repo pullRequestRepository, method, relative string, body, result any) error {
	account, err := h.choose(ctx, repo)
	if err != nil {
		return err
	}
	path := gitHubRepositoryPath(repo)
	err = h.request(ctx, account.Token, method, path+relative, body, result)
	var github *githubPullError
	if errors.As(err, &github) && github.Code == "auth-failed" {
		h.mu.Lock()
		delete(h.chosen, strings.ToLower(path))
		h.mu.Unlock()
	}
	return err
}

func (h *pullRequestGitHub) request(parent context.Context, token, method, path string, body, result any) error {
	h.mu.Lock()
	limited := h.limited[token]
	h.mu.Unlock()
	if time.Now().Before(limited) {
		return &githubPullError{Code: "rate-limited", Message: "GitHub 的请求额度用完了，" + limited.Local().Format(time.TimeOnly) + " 后恢复。"}
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	var input io.Reader
	if body != nil {
		input = bytes.NewReader(encodeJSON(body))
	}
	request, err := gitHubAPIRequest(ctx, method, path, token, input)
	if err != nil {
		return &githubPullError{Code: "request-failed", Message: "无法建立 GitHub 请求。"}
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := h.http.Do(request)
	if err != nil {
		return &githubPullError{Code: "request-failed", Message: strings.ReplaceAll(err.Error(), token, "***")}
	}
	defer response.Body.Close()
	h.noteResponseLimit(token, response)
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || len(data) > limit {
		return &githubPullError{Code: "request-failed", Message: "无法读取完整的 GitHub 回应。"}
	}
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		if result == nil {
			return nil
		}
		if err := json.Unmarshal(data, result); err == nil {
			return nil
		}
		return &githubPullError{Code: "request-failed", Message: "GitHub 回应格式无效。"}
	}
	return h.responseError(token, response, data)
}

func gitHubAPIRequest(ctx context.Context, method, path, token string, body io.Reader) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, method, "https://api.github.com"+path, body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	request.Header.Set("User-Agent", "helico")
	return request, nil
}

func (h *pullRequestGitHub) noteResponseLimit(token string, response *http.Response) {
	remaining, remainingErr := strconv.Atoi(response.Header.Get("X-RateLimit-Remaining"))
	reset, resetErr := strconv.ParseInt(response.Header.Get("X-RateLimit-Reset"), 10, 64)
	if remainingErr == nil && resetErr == nil && remaining < 50 && reset > 0 {
		h.limit(token, time.Unix(reset, 0))
	}
}

func (h *pullRequestGitHub) responseError(token string, response *http.Response, data []byte) error {
	detail := gitHubFailureDetail(data, token)
	failure := &githubPullError{Code: "request-failed", Message: detail, status: response.StatusCode}
	remaining, remainingErr := strconv.Atoi(response.Header.Get("X-RateLimit-Remaining"))
	switch {
	case response.StatusCode == 401:
		h.mu.Lock()
		h.accountsEnd = time.Time{}
		h.mu.Unlock()
		failure.Code = "auth-failed"
	case response.StatusCode == 429 || response.StatusCode == 403 &&
		(remainingErr == nil && remaining == 0 || strings.Contains(strings.ToLower(detail), "rate limit")):
		if retry, err := strconv.ParseInt(response.Header.Get("Retry-After"), 10, 32); err == nil && retry > 0 {
			h.limit(token, time.Now().Add(time.Duration(retry)*time.Second))
		}
		failure.Code = "rate-limited"
	case response.StatusCode == 403:
		failure.Code = "forbidden"
	case response.StatusCode == 404:
		failure.Code = "not-found"
	}
	if failure.Message == "" {
		failure.Message = fmt.Sprintf("GitHub 返回 %d。", response.StatusCode)
	}
	return failure
}

func (h *pullRequestGitHub) limit(token string, until time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if until.After(h.limited[token]) {
		h.limited[token] = until
	}
}

func gitHubFailureDetail(data []byte, token string) string {
	var failure struct {
		Message string
		Errors  []struct{ Message string }
	}
	if json.Unmarshal(data, &failure) != nil {
		return ""
	}
	var messages []string
	if message := strings.TrimSpace(failure.Message); message != "" {
		messages = append(messages, message)
	}
	for _, problem := range failure.Errors {
		if message := strings.TrimSpace(problem.Message); message != "" {
			messages = append(messages, message)
		}
	}
	return strings.ReplaceAll(strings.Join(messages, "："), token, "***")
}

type githubPull struct {
	Number  int
	HTMLURL string `json:"html_url"`
	State   string
	Draft   bool
	Title   string
	Head    struct {
		SHA, Ref string
		Repo     *struct{ Owner struct{ Login string } }
	}
	Base      struct{ Ref string }
	Mergeable *bool
	MergedAt  *time.Time `json:"merged_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

func (h *pullRequestGitHub) pullsByHead(ctx context.Context, repo pullRequestRepository, branch string) ([]githubPull, error) {
	query := url.Values{"head": {repo.Owner + ":" + branch}, "state": {"all"}, "sort": {"updated"}, "direction": {"desc"}, "per_page": {"10"}}
	var pulls []githubPull
	err := h.call(ctx, repo, "GET", "/pulls?"+query.Encode(), nil, &pulls)
	return pulls, err
}

func rejectGitHubPull(err error) error {
	var host *githubPullError
	if errors.As(err, &host) {
		return protocol.Reject("pull-request-"+host.Code, host.Message)
	}
	return protocol.Reject("pull-request-request-failed", err.Error())
}
