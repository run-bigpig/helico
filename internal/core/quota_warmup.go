package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"helico/internal/agents/accounts"
	"helico/internal/daemon"
	"helico/internal/store"
)

const quotaWarmupPrompt = "Reply with exactly OK. Do not use any tools."
const quotaWarmupOutputLimit = 2 << 20

var warmupMCPName = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
var errQuotaWarmupUncertain = errors.New("预热结果未确认，本次不会自动重发")
var errQuotaWarmupFailed = errors.New("额度预热失败或超时")

func (s *Server) runScheduledWarmup(ctx context.Context, ref accounts.Ref, policy store.SavedUsageAutomationPolicy, reading agentUsage, actions []store.UsageAutomationAction, at time.Time) error {
	if len(policy.Daily) == 0 && !policy.AfterReset || reading.Status != "ok" {
		return nil
	}
	now := at.UnixMilli()
	var session, unused *usageWindow
	for _, window := range reading.Windows {
		if window.Model != nil {
			continue
		}
		if window.UsedPercent >= 100 && (window.ResetsAt == nil || *window.ResetsAt > now) {
			return nil
		}
		if window.Kind == "session" {
			session = &window
		}
		if unused == nil && idleUsageWindow(window, now) {
			unused = &window
		}
	}
	if unused == nil {
		return nil
	}
	loc, err := time.LoadLocation(policy.TimeZone)
	if err != nil {
		return err
	}
	var slot string
	heldForDaily := false
	minutes := 300
	if session != nil {
		minutes = session.WindowMinutes
		if idleUsageWindow(*session, now) {
			daily, next := dailyWarmupSlot(policy.Daily, at.In(loc))
			slot, heldForDaily = daily, next < minutes
		}
	}
	if slot == "" && policy.AfterReset && !heldForDaily &&
		!slices.ContainsFunc(actions, func(action store.UsageAutomationAction) bool {
			return action.Kind == "warmup" && action.State != "failed" && action.Until > now
		}) {
		slot = fmt.Sprintf("reset/%s/%d", unused.Kind, *unused.ResetsAt)
	}
	if slot == "" {
		return nil
	}
	id := fmt.Sprintf("warmup/%s/%s/%s", ref.Agent, ref.ID, slot)
	action, err := s.usageAction(ctx, ref, "warmup", id, at.Add(time.Duration(minutes)*time.Minute).UnixMilli())
	if err != nil || action.State == "completed" || action.State == "pending" && action.Attempts > 0 ||
		action.Attempts >= 3 || action.Next > now {
		return err
	}
	account, found := s.usageAutomationAccount(ref)
	if !found {
		return nil
	}
	if action.Attempts == 0 && ref.Agent == "claude" {
		// The current identity was already checked against the saved policy for this pass.
		action.Identity = policy.Identity
	}
	if !sameText(action.Identity, policy.Identity) {
		return nil
	}
	action.Attempts++
	backoff := 15 * time.Minute * time.Duration(1<<(action.Attempts-1))
	action.At, action.Next, action.State, action.Detail = now, at.Add(backoff).UnixMilli(), "pending", new("started")
	saved, err := s.db.SaveUsageAutomationAction(ctx, action)
	if err != nil || !saved {
		return err
	}
	err = s.warmUsageAccount(ctx, account.Account, policy)
	switch {
	case err == nil:
		s.refreshManagedAccountUsage(ctx, account.Account, true)
		action.State, action.Detail = "completed", new("completed")
	case errors.Is(err, errQuotaWarmupUncertain):
		action.Detail = new(err.Error())
	default:
		action.State, action.Detail = "failed", new(err.Error())
	}
	settle, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, saveErr := s.db.SaveUsageAutomationAction(settle, action)
	return saveErr
}

func (s *Server) warmUsageAccount(ctx context.Context, account accounts.Account, policy store.SavedUsageAutomationPolicy) error {
	program, prefix := accountCLI(account.Agent)
	if program == "" {
		return errors.New("找不到预热所需的 Agent CLI")
	}
	id, env, err := s.prepareAgentAccount(account.Agent, &account.ID)
	if err != nil {
		return err
	}
	if id != account.ID {
		return errors.New("没有可用于额度预热的账号")
	}
	var matches bool
	if account.Agent == "codex" {
		auth, signedIn := s.usageCreditCredentials(accounts.Ref{Agent: account.Agent, ID: account.ID})
		matches = signedIn && codexPolicyMatches(policy, auth)
	} else {
		signedIn, current := s.readAccountIdentity(ctx, account)
		matches = signedIn != nil && *signedIn && sameText(current, policy.Identity)
	}
	if !matches {
		return errors.New("额度预热前账号身份已改变")
	}
	if env == nil {
		env = make(map[string]string)
	}
	if _, err := s.sessionDaemon(ctx); err != nil {
		return err
	}
	conn, err := daemon.Dial(ctx, s.dataHome)
	if err != nil {
		return err
	}
	defer conn.Close()
	dir, err := os.MkdirTemp("", "helico-warmup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	model, answer := "haiku", filepath.Join(dir, "answer.txt")
	if account.Agent == "codex" {
		model = "gpt-6-luna"
	}
	args := quichelicoArgs(account.Agent, &model, answer)
	if account.Agent == "codex" {
		probe := append(slices.Clone(prefix), "mcp", "list", "--json")
		printed, err := runWarmupCommand(ctx, conn, daemon.Launch{Command: program, Args: probe, Cwd: dir, Env: env})
		if err != nil {
			// Listing MCP servers is read-only and can safely be retried.
			return errors.New("无法读取 Codex 的 MCP 配置")
		}
		var servers []struct{ Name string }
		if json.Unmarshal([]byte(printed), &servers) != nil || servers == nil {
			return errors.New("无法读取 Codex 的 MCP 配置")
		}
		guarded := slices.Clone(args[:len(args)-2])
		for _, server := range servers {
			if !warmupMCPName.MatchString(server.Name) {
				return errors.New("Codex 的 MCP 名称无法用于额度预热")
			}
			guarded = append(guarded, "-c", "mcp_servers."+server.Name+".enabled=false")
		}
		args = guarded
	}
	args = append(append(slices.Clone(prefix), args...), "--", quotaWarmupPrompt)
	startedAt := time.Now()
	printed, err := runWarmupCommand(ctx, conn, daemon.Launch{Command: program, Args: args, Cwd: dir, Env: env})
	if err != nil {
		return err
	}
	var text string
	if account.Agent == "codex" {
		metering, failed := codexQuickMetering(printed, &model)
		s.recordQuickUsage(ctx, "", accounts.Ref{Agent: account.Agent, ID: account.ID}, policy.Identity, startedAt, time.Now().UnixMilli(), "warmup", metering, false)
		if failed {
			return errors.New("额度预热未收到回答")
		}
		if body, err := os.ReadFile(answer); err == nil {
			text = string(body)
		}
	} else {
		s.recordQuickUsage(ctx, "", accounts.Ref{Agent: account.Agent, ID: account.ID}, policy.Identity, startedAt, time.Now().UnixMilli(), "warmup", parseClaudeMetering([]byte(printed), &model), false)
		var result struct {
			Result  string
			IsError bool `json:"is_error"`
		}
		if json.Unmarshal([]byte(printed), &result) == nil && !result.IsError {
			text = result.Result
		}
	}
	if strings.TrimSpace(text) == "" {
		return errors.New("额度预热未收到回答")
	}
	return nil
}

func runWarmupCommand(parent context.Context, conn *daemon.Client, launch daemon.Launch) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	var session struct{ SessionID string }
	if err := conn.Call(ctx, "spawnPipe", launch, &session); err != nil {
		return "", errQuotaWarmupUncertain
	}
	ref := map[string]string{"sessionId": session.SessionID}
	var snapshot daemon.Snapshot
	finished := false
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(parent), 3*time.Second)
		defer cancel()
		if !finished {
			_ = conn.Call(cleanup, "kill", map[string]any{"sessionId": session.SessionID, "force": true}, nil)
		}
		_ = conn.Call(cleanup, "release", ref, nil)
	}()
	for {
		if err := conn.Call(ctx, "attach", ref, &snapshot); err != nil {
			return "", errQuotaWarmupUncertain
		}
		finished = snapshot.Exited
		if snapshot.BufferStart != 0 || len(snapshot.Buffer) > quotaWarmupOutputLimit {
			return "", errQuotaWarmupFailed
		}
		if finished {
			if snapshot.ExitCode == nil || *snapshot.ExitCode != 0 {
				return "", errQuotaWarmupFailed
			}
			return snapshot.Buffer, nil
		}
		for {
			select {
			case <-ctx.Done():
				return "", errQuotaWarmupUncertain
			case <-conn.Done():
				return "", errQuotaWarmupUncertain
			case event := <-conn.Events():
				if event.SessionID != session.SessionID {
					continue
				}
				if event.Event == "exit" {
					finished = true
				}
				if event.Event == "data" && event.Offset != nil && *event.Offset+int64(len(event.Data)) > quotaWarmupOutputLimit {
					return "", errQuotaWarmupFailed
				}
			}
			if finished {
				break
			}
		}
	}
}
