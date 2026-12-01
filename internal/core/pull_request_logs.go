package core

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

var pullRequestJobID = regexp.MustCompile(`^[0-9]{1,20}$`)
var pullRequestLogTimestamp = regexp.MustCompile(`^\x{FEFF}?[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z ?`)
var pullRequestLogANSI = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

func (h *pullRequestGitHub) jobLogTail(ctx context.Context, repo pullRequestRepository, jobID string) string {
	if !pullRequestJobID.MatchString(jobID) {
		return ""
	}
	account, err := h.choose(ctx, repo)
	if err != nil {
		return ""
	}
	h.mu.Lock()
	limited := h.limited[account.Token]
	h.mu.Unlock()
	if time.Now().Before(limited) {
		return ""
	}
	client := *h.http
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Jar = nil
	requestCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet,
		"https://api.github.com"+gitHubRepositoryPath(repo)+"/actions/jobs/"+jobID+"/logs", nil)
	if err != nil {
		cancel()
		return ""
	}
	request.Header.Set("Authorization", "Bearer "+account.Token)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	request.Header.Set("User-Agent", "helico")
	response, err := client.Do(request)
	if err != nil {
		cancel()
		return ""
	}
	h.noteResponseLimit(account.Token, response)
	location := pullRequestLogLocation(response)
	_ = response.Body.Close()
	cancel()
	if location == "" {
		return ""
	}
	logCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	request, err = http.NewRequestWithContext(logCtx, http.MethodGet, location, nil)
	if err != nil {
		return ""
	}
	request.Header.Set("User-Agent", "helico")
	log, err := client.Do(request)
	if err != nil {
		return ""
	}
	defer log.Body.Close()
	if log.StatusCode < 200 || log.StatusCode >= 300 {
		return ""
	}
	tail, err := pullRequestReadLogTail(log.Body)
	if err != nil {
		return ""
	}
	return strings.ReplaceAll(tail, account.Token, "***")
}

func pullRequestLogLocation(response *http.Response) string {
	if !slices.Contains([]int{301, 302, 307}, response.StatusCode) {
		return ""
	}
	target, err := url.Parse(response.Header.Get("Location"))
	if err != nil || target.Scheme != "https" || target.User != nil || target.Port() != "" && target.Port() != "443" {
		return ""
	}
	host := strings.ToLower(target.Hostname())
	if strings.HasSuffix(host, ".blob.core.windows.net") || strings.HasSuffix(host, ".actions.githubusercontent.com") {
		return target.String()
	}
	return ""
}

func pullRequestReadLogTail(body io.Reader) (string, error) {
	const limit = 256 << 10
	buffer := make([]byte, limit)
	end, length := 0, 0
	for {
		count, err := body.Read(buffer[end:])
		end = (end + count) % limit
		length = min(limit, length+count)
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	if length < limit {
		buffer = buffer[:length]
	} else {
		buffer = append(buffer[end:limit:limit], buffer[:end]...)
	}
	lines := strings.Split(string(buffer), "\n")
	lastError := -1
	for i, line := range lines {
		line = pullRequestLogANSI.ReplaceAllString(pullRequestLogTimestamp.ReplaceAllString(strings.TrimSuffix(line, "\r"), ""), "")
		lines[i] = line
		if strings.HasPrefix(line, "##[error]") {
			lastError = i
		}
	}
	if lastError >= 0 {
		lines = lines[:lastError+1]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines[max(0, len(lines)-150):], "\n"), nil
}
