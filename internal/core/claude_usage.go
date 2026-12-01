package core

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/unicode/norm"

	"helico/internal/agents/claude"
	"helico/internal/agents/cli"
)

const claudeUsageURL = "https://api.anthropic.com/api/oauth/usage?cedar_ember=1"

type claudeUsagePoll struct {
	mu          sync.Mutex
	lastRefresh time.Time
	versionAt   time.Time
	version     string
	wake        chan struct{}
}

type claudeUsageCredentials struct {
	AccessToken string  `json:"accessToken"`
	Plan        *string `json:"subscriptionType"`
}

func parseClaudeUsageCredentials(raw []byte) (claudeUsageCredentials, bool) {
	var data struct{ ClaudeAiOauth claudeUsageCredentials }
	ok := json.Unmarshal(raw, &data) == nil && strings.TrimSpace(data.ClaudeAiOauth.AccessToken) != ""
	return data.ClaudeAiOauth, ok
}

func claudeKeychainService(home string) string {
	const service = "Claude Code-credentials"
	if home == "" {
		return service
	}
	hash := sha256.Sum256([]byte(norm.NFC.String(home)))
	return fmt.Sprintf("%s-%x", service, hash[:4])
}

func readGenericKeychainPassword(parent context.Context, service, account string) []byte {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	args := []string{"find-generic-password", "-s", service, "-w"}
	if account != "" {
		args = append(args, "-a", account)
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/security", args...)
	cmd.WaitDelay = time.Second
	var output cli.ProbeBuffer
	cmd.Stdout = &output
	if cmd.Run() != nil {
		return nil
	}
	return output.Bytes()
}

func readClaudeUsageCredentials(ctx context.Context, userHome string) (claudeUsageCredentials, bool) {
	return readClaudeUsageCredentialsAt(ctx, userHome, "")
}

func readClaudeUsageCredentialsAt(ctx context.Context, userHome, home string) (claudeUsageCredentials, bool) {
	if home == "" {
		home = os.Getenv("CLAUDE_CONFIG_DIR")
	}
	if actualHome, err := os.UserHomeDir(); runtime.GOOS == "darwin" && err == nil && actualHome == userHome {
		service := claudeKeychainService(home)
		if home != "" {
			if current, err := user.Current(); err == nil {
				if raw := readGenericKeychainPassword(ctx, service, current.Username); len(raw) != 0 {
					return parseClaudeUsageCredentials(raw)
				}
			}
		}
		if raw := readGenericKeychainPassword(ctx, service, ""); len(raw) != 0 {
			return parseClaudeUsageCredentials(raw)
		}
	}
	if home == "" {
		home = filepath.Join(userHome, ".claude")
	}
	file, err := os.Open(filepath.Join(home, ".credentials.json"))
	if err != nil {
		return claudeUsageCredentials{}, false
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 1<<20))
	if err != nil {
		return claudeUsageCredentials{}, false
	}
	return parseClaudeUsageCredentials(raw)
}

type claudeQuotaWindow struct {
	Utilization *float64
	ResetsAt    json.RawMessage `json:"resets_at"`
}

func claudeWindow(kind string, model *string, used *float64, resetsAt json.RawMessage) *usageWindow {
	if used == nil {
		return nil
	}
	minutes := 300
	if kind == "weekly" {
		minutes = 10080
	}
	return &usageWindow{Kind: kind, Model: model, UsedPercent: min(100, max(0, *used)), WindowMinutes: minutes, ResetsAt: parseUsageResetTime(resetsAt)}
}

func parseClaudeUsageWindows(body map[string]json.RawMessage) []usageWindow {
	windows := []usageWindow{}
	add := func(window *usageWindow) {
		if window != nil {
			windows = append(windows, *window)
		}
	}
	readWindow := func(key, kind string, model *string) {
		var field claudeQuotaWindow
		if json.Unmarshal(body[key], &field) == nil {
			add(claudeWindow(kind, model, field.Utilization, field.ResetsAt))
		}
	}
	readWindow("five_hour", "session", nil)
	readWindow("seven_day", "weekly", nil)
	var scoped []struct {
		Kind     string
		Percent  *float64
		ResetsAt json.RawMessage `json:"resets_at"`
		Scope    struct {
			Model struct {
				DisplayName string `json:"display_name"`
			}
		}
	}
	models := make(map[string]bool)
	if json.Unmarshal(body["limits"], &scoped) == nil {
		for _, limit := range scoped {
			model := strings.TrimSpace(limit.Scope.Model.DisplayName)
			if limit.Kind == "weekly_scoped" && model != "" && !models[model] {
				models[model] = true
				add(claudeWindow("weekly", &model, limit.Percent, limit.ResetsAt))
			}
		}
	}
	for _, model := range []string{"Opus", "Sonnet", "Fable"} {
		if !models[model] {
			readWindow("seven_day_"+strings.ToLower(model), "weekly", &model)
		}
	}
	return windows
}

func parseClaudeResetCredits(raw json.RawMessage) *usageResetCredits {
	var data struct {
		Eligible         *bool
		IneligibleReason string `json:"ineligible_reason"`
		Grants           []struct {
			Label      string
			ResetsLeft float64         `json:"resets_left"`
			EndsAt     json.RawMessage `json:"ends_at"`
			Clears     []string
		}
	}
	if json.Unmarshal(raw, &data) != nil {
		return nil
	}
	credits := &usageResetCredits{Credits: []usageResetCredit{}}
	if data.Eligible != nil && !*data.Eligible {
		if data.IneligibleReason == "cli_version" {
			credits.BlockedBy = new(data.IneligibleReason)
			return credits
		}
		return nil
	}
	for _, grant := range data.Grants {
		credit := usageResetCredit{ExpiresAt: parseUsageResetTime(grant.EndsAt), Label: optionalText(strings.TrimSpace(grant.Label)), Clears: []string{}}
		for _, window := range grant.Clears {
			kind := map[string]string{"five_hour": "session", "seven_day": "weekly"}[window]
			if kind != "" && !slices.Contains(credit.Clears, kind) {
				credit.Clears = append(credit.Clears, kind)
			}
		}
		for range int(min(50, max(0, math.Floor(grant.ResetsLeft)))) {
			credits.Credits = append(credits.Credits, credit)
		}
	}
	credits.Available = len(credits.Credits)
	if credits.Available == 0 {
		return nil
	}
	sortUsageCredits(credits.Credits)
	return credits
}

func readClaudeUsage(ctx context.Context, transport http.RoundTripper, auth claudeUsageCredentials, version string, reading agentUsage) agentUsage {
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+auth.AccessToken)
	headers.Set("anthropic-beta", "oauth-2025-04-20")
	headers.Set("User-Agent", "claude-cli/"+version+" (external, cli)")
	raw, problem := requestUsageJSON(ctx, transport, claudeUsageURL, headers, nil)
	if problem != "" {
		reading.Status, reading.Error = "error", &problem
		return reading
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(raw, &body) != nil || body == nil {
		reading.Status, reading.Error = "error", new("request-failed")
		return reading
	}
	reading.Plan = auth.Plan
	reading.Windows = parseClaudeUsageWindows(body)
	reading.ResetCredits = parseClaudeResetCredits(body["cedar_ember"])
	return reading
}

func (s *Server) refreshClaudeUsage(ctx context.Context) {
	poll := &s.agentUsage.claude
	poll.mu.Lock()
	defer poll.mu.Unlock()
	if ctx.Err() != nil || time.Since(poll.lastRefresh) < 30*time.Second {
		return
	}
	poll.lastRefresh = time.Now()
	auth, authenticated := readClaudeUsageCredentials(ctx, s.home)
	program := cli.Find("claude", filepath.SplitList(os.Getenv("PATH")))
	reading := agentUsage{Agent: "claude", Account: "default", Status: "ok", Windows: []usageWindow{}, UpdatedAt: poll.lastRefresh.UnixMilli()}
	if authenticated {
		if time.Since(poll.versionAt) >= time.Hour {
			poll.version, poll.versionAt = "2.1.0", time.Now()
			if program != "" {
				if check, _ := cli.ProbeVersion(ctx, program); check.Version != nil {
					poll.version = *check.Version
				}
			}
		}
		reading = readClaudeUsage(ctx, s.agentUsage.transport, auth, poll.version, reading)
	} else if program == "" {
		s.agentUsage.mu.RLock()
		_, existing := s.agentUsage.list["claude"]
		s.agentUsage.mu.RUnlock()
		if !existing {
			return
		}
		reading.Status = "signed-out"
	} else if signedIn := probeClaudeAuth(ctx, program, s.home); signedIn == nil {
		reading.Status, reading.Error = "error", new("request-failed")
	} else if !*signedIn {
		reading.Status = "signed-out"
	}
	if ctx.Err() == nil {
		s.updateAgentUsage(reading, false)
	}
}

func claudeEventWindow(key string, used *float64, resetsAt json.RawMessage) *usageWindow {
	switch key {
	case "five_hour":
		return claudeWindow("session", nil, used, resetsAt)
	case "seven_day":
		return claudeWindow("weekly", nil, used, resetsAt)
	case "seven_day_opus":
		return claudeWindow("weekly", new("Opus"), used, resetsAt)
	case "seven_day_sonnet":
		return claudeWindow("weekly", new("Sonnet"), used, resetsAt)
	}
	return nil
}

func (s *Server) recordClaudeQuota(stage *chatSession, limit *claude.RateLimit, at int64) {
	if stage.usesModelProvider || stage.chat.locked {
		return
	}
	reading := agentUsage{Agent: "claude", Account: stageAccount(stage), Status: "ok", Windows: []usageWindow{}, UpdatedAt: at}
	for _, key := range []string{"five_hour", "seven_day", "seven_day_opus", "seven_day_sonnet"} {
		if limit.Status == "rejected" && key == limit.Kind {
			reading.Windows = append(reading.Windows, *claudeEventWindow(key, new(100.0), limit.ResetsAt))
			continue
		}
		var value struct {
			Utilization *float64
			ResetsAt    json.RawMessage
		}
		if json.Unmarshal(limit.Windows[key], &value) == nil && value.Utilization != nil {
			reading.Windows = append(reading.Windows, *claudeEventWindow(key, new(*value.Utilization*100), value.ResetsAt))
		}
	}
	if len(reading.Windows) > 0 {
		s.updateAgentUsage(reading, true)
	}
	if len(reading.Windows) == 0 || limit.Status != "" && limit.Status != "allowed" {
		s.agentUsage.mu.RLock()
		select {
		case s.agentUsage.claude.wake <- struct{}{}:
		default:
		}
		s.agentUsage.mu.RUnlock()
	}
}

var legacyClaudeLimit = regexp.MustCompile(`Claude AI usage limit reached\|(\d{10})`)

func claudeLimitMessage(failure string) (bool, *int64) {
	if match := legacyClaudeLimit.FindStringSubmatch(failure); match != nil {
		return true, parseUsageResetTime(json.RawMessage(match[1]))
	}
	message := strings.TrimSpace(failure)
	return strings.HasPrefix(message, "You've hit your") || strings.HasPrefix(message, "You've reached your"), nil
}
