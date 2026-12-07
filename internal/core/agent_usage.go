package core

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"helico/internal/agents/accounts"
	"helico/internal/agents/jsonrpc"
	"helico/internal/store"
)

type usageWindow struct {
	Kind          string           `json:"kind"`
	Model         *string          `json:"model"`
	UsedPercent   float64          `json:"usedPercent"`
	WindowMinutes int              `json:"windowMinutes"`
	ResetsAt      *int64           `json:"resetsAt"`
	RecentRate    *usageRecentRate `json:"recentRate,omitempty"`
}

type agentUsage struct {
	Agent        string             `json:"agent"`
	Account      string             `json:"account"`
	Status       string             `json:"status"`
	Windows      []usageWindow      `json:"windows"`
	Plan         *string            `json:"plan"`
	Error        *string            `json:"error"`
	UpdatedAt    int64              `json:"updatedAt"`
	ResetCredits *usageResetCredits `json:"resetCredits"`
	GlobalResets *usageGlobalResets `json:"globalResets,omitempty"`
	refilledAt   int64
}

type agentUsageChanged struct {
	Usage agentUsage `json:"usage"`
}

type agentUsageReadings struct {
	mu            sync.RWMutex
	list          map[string]agentUsage
	refreshMu     sync.Mutex
	lastRefresh   time.Time
	transport     http.RoundTripper
	pollDone      chan struct{}
	claude        claudeUsagePoll
	zcode         usageRefreshGate
	cursor        usageRefreshGate
	gemini        googleUsagePoll
	antigravity   googleUsagePoll
	announcements resetAnnouncementTracker
}

func (controller *agentUsageReadings) wait() {
	controller.mu.RLock()
	usageDone := controller.pollDone
	announcementsDone := controller.announcements.done
	controller.mu.RUnlock()
	if usageDone != nil {
		<-usageDone
	}
	if announcementsDone != nil {
		<-announcementsDone
	}
}

type usageRefreshGate struct {
	mu          sync.Mutex
	lastRefresh time.Time
}

type codexQuotaWindow struct {
	UsedPercent        *float64
	WindowDurationMins *float64
	ResetsAt           *int64
}

func (w *codexQuotaWindow) usage(fallback string) *usageWindow {
	if w == nil || w.UsedPercent == nil {
		return nil
	}
	kind := fallback
	if w.WindowDurationMins != nil {
		switch minutes := *w.WindowDurationMins; {
		case math.Abs(minutes-300) <= 1:
			kind = "session"
		case math.Abs(minutes-10080) <= 1:
			kind = "weekly"
		}
	}
	result := &usageWindow{Kind: kind, WindowMinutes: 300, UsedPercent: min(100, max(0, *w.UsedPercent))}
	if kind == "weekly" {
		result.WindowMinutes = 10080
	}
	if w.ResetsAt != nil && *w.ResetsAt > 0 && *w.ResetsAt <= math.MaxInt64/1000 {
		result.ResetsAt = new(*w.ResetsAt * 1000)
	}
	return result
}

func (s *Server) recordCodexQuota(stage *chatSession, params json.RawMessage, at int64) {
	// User-provided model providers and channel sessions have their own limits.
	if stage.usesModelProvider || stage.chat.locked {
		return
	}
	var update struct {
		RateLimits struct {
			LimitID            *string
			Primary, Secondary *codexQuotaWindow
			PlanType           *string
		}
	}
	if json.Unmarshal(params, &update) != nil {
		return
	}
	limits := update.RateLimits
	if limits.LimitID != nil && *limits.LimitID != "" && *limits.LimitID != "codex" {
		return
	}
	windows := []usageWindow{}
	for _, window := range []*usageWindow{limits.Primary.usage("session"), limits.Secondary.usage("weekly")} {
		if window != nil {
			windows = append(windows, *window)
		}
	}
	if len(windows) != 0 {
		s.updateAgentUsage(agentUsage{Agent: "codex", Account: stageAccount(stage), Status: "ok",
			Windows: windows, Plan: limits.PlanType, UpdatedAt: at}, true)
	}
}

func stageAccount(stage *chatSession) string {
	if stage.account == "" {
		return "default"
	}
	return stage.account
}

func accountUsageKey(agent, account string) string {
	if account == "" || account == "default" {
		return agent
	}
	return agent + "/" + account
}

func (s *Server) updateAgentUsage(reading agentUsage, sparse bool) {
	ref := accounts.Ref{Agent: reading.Agent, ID: reading.Account}
	managed := accounts.Supports(reading.Agent)
	var identity *string
	if managed {
		s.accounts.mu.Lock()
		account, exists := s.loadAccountsLocked().Find(ref)
		if !exists {
			s.accounts.mu.Unlock()
			return
		}
		defer s.accounts.mu.Unlock()
		identity = account.Email
		if ref.Agent == "codex" {
			if auth, signedIn := s.usageCreditCredentials(ref); signedIn {
				identity = auth.email()
			}
		}
	}
	s.agentUsage.mu.Lock()
	key := accountUsageKey(reading.Agent, reading.Account)
	prior := s.agentUsage.list[key]
	if prior.UpdatedAt > reading.UpdatedAt {
		s.agentUsage.mu.Unlock()
		return
	}
	reading.refilledAt = prior.refilledAt
	if reading.Status == "error" && prior.UpdatedAt != 0 {
		reading.Windows, reading.Plan, reading.ResetCredits = prior.Windows, prior.Plan, prior.ResetCredits
		reading.UpdatedAt = prior.UpdatedAt
	}
	if reading.Status == "ok" {
		windows := reading.Windows
		// Claude events report individual windows. Codex sends the current set of windows.
		mergeWindows := sparse && reading.Agent == "claude"
		if mergeWindows {
			reading.Windows = slices.Clone(prior.Windows)
		}
		if sparse {
			if reading.Plan == nil {
				reading.Plan = prior.Plan
			}
			reading.ResetCredits = prior.ResetCredits
		}
		for _, fresh := range windows {
			matches := func(window usageWindow) bool {
				return window.Kind == fresh.Kind && sameText(window.Model, fresh.Model)
			}
			if previous := slices.IndexFunc(prior.Windows, matches); previous >= 0 &&
				prior.Windows[previous].UsedPercent >= 100 && fresh.UsedPercent < 100 {
				reading.refilledAt = reading.UpdatedAt
			}
			if mergeWindows {
				if existing := slices.IndexFunc(reading.Windows, matches); existing >= 0 {
					reading.Windows[existing] = fresh
				} else {
					reading.Windows = append(reading.Windows, fresh)
				}
			}
		}
	}
	if s.agentUsage.list == nil {
		s.agentUsage.list = make(map[string]agentUsage)
	}
	reading.GlobalResets = s.agentUsage.announcements.values[reading.Agent]
	reading = s.withQuotaForecastRates(s.ctx, reading, identity)
	s.agentUsage.list[key] = reading
	s.broadcast("usage.changed", agentUsageChanged{Usage: reading})
	s.agentUsage.mu.Unlock()
	if managed {
		s.observeAccountUsageLocked(ref, reading)
	}
	s.wakeSchedules()
}

func (s *Server) StartAgentUsage() {
	s.startUsageAutomation()
	s.startUsageScans()
	s.agentUsage.mu.Lock()
	defer s.agentUsage.mu.Unlock()
	if s.agentUsage.pollDone != nil || s.ctx.Err() != nil {
		return
	}
	s.agentUsage.pollDone = make(chan struct{})
	s.agentUsage.claude.wake = make(chan struct{}, 1)
	announcements := &s.agentUsage.announcements
	announcements.wake, announcements.done = make(chan struct{}, 1), make(chan struct{})
	go s.pollResetAnnouncements(s.ctx, announcements.wake, announcements.done)
	go func(done chan struct{}, claudeWake <-chan struct{}) {
		defer close(done)
		ticker := time.NewTicker(15 * time.Minute)
		defer ticker.Stop()
		s.refreshAgentUsage(s.ctx)
		for s.ctx.Err() == nil {
			select {
			case <-s.ctx.Done():
				return
			case <-ticker.C:
				s.refreshAgentUsage(s.ctx)
			case <-claudeWake:
				s.refreshClaudeUsage(s.ctx)
			}
		}
	}(s.agentUsage.pollDone, s.agentUsage.claude.wake)
}

func (s *Server) refreshAgentUsage(ctx context.Context) {
	var pending sync.WaitGroup
	pending.Go(func() { s.refreshCodexUsage(ctx) })
	pending.Go(func() { s.refreshZCodeUsage(ctx) })
	pending.Go(func() { s.refreshCursorUsage(ctx) })
	pending.Go(func() { s.refreshGeminiUsage(ctx) })
	pending.Go(func() { s.refreshAntigravityUsage(ctx) })
	pending.Go(func() {
		for _, account := range s.knownAccounts() {
			if account.ID != "default" {
				s.refreshManagedAccountUsage(ctx, account.Account, false)
			}
		}
	})
	s.refreshClaudeUsage(ctx)
	pending.Wait()
}

func (s *Server) agentUsagePolling() bool {
	s.agentUsage.mu.RLock()
	defer s.agentUsage.mu.RUnlock()
	return s.agentUsage.pollDone != nil
}

func (s *Server) refreshCodexUsage(parent context.Context) {
	usage := &s.agentUsage
	usage.refreshMu.Lock()
	defer usage.refreshMu.Unlock()
	if time.Since(usage.lastRefresh) < 30*time.Second {
		return
	}
	if parent.Err() != nil {
		return
	}
	began := time.Now()
	usage.lastRefresh = began
	home := s.accountHomes().Config("codex")
	if auth, ok := codexUsageToken(home); ok {
		ctx, cancel := context.WithTimeout(parent, 12*time.Second)
		defer cancel()
		reading := readCodexUsage(ctx, usage.transport, auth, began.UnixMilli())
		if parent.Err() == nil {
			s.updateAgentUsage(reading, false)
		}
		return
	}
	var live *chatSession
	s.chatSessions.Range(func(_, value any) bool {
		stage := value.(*chatSession)
		stage.mu.Lock()
		defer stage.mu.Unlock()
		if stage.exited || stage.starting || stage.chat.agent != "codex" || stage.usesModelProvider || stage.chat.locked || stageAccount(stage) != "default" {
			return true
		}
		live = stage
		return false
	})
	if live == nil {
		// A previously signed-in account disappears as soon as its CLI signs out.
		s.updateAgentUsage(agentUsage{Agent: "codex", Account: "default", Status: "signed-out",
			Windows: []usageWindow{}, UpdatedAt: began.UnixMilli()}, false)
		return
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	conn, err := s.readyDaemon(ctx)
	if err != nil {
		return
	}
	result, err := s.callCodex(ctx, conn, live, jsonrpc.Request(uuid.NewString(), "account/rateLimits/read", nil))
	if err == nil {
		s.recordCodexQuota(live, result.Result, time.Now().UnixMilli())
	}
}

func parseUsageKinds(raw json.RawMessage) ([]string, error) {
	var issues taskParamIssues
	fields := issues.params(raw)
	if fields == nil {
		return nil, issues.err()
	}
	encoded, present := fields["windowKinds"]
	if !present {
		return nil, nil
	}
	kinds := []string{}
	issues.array(encoded, "windowKinds", 0, 0, func(item json.RawMessage, index int) {
		if kind := issues.text(item, []any{"windowKinds", index}, 0, 0, false); kind != nil {
			kinds = append(kinds, *kind)
		}
	})
	return kinds, issues.err()
}

func (c *client) readableUsageKinds() []string {
	if c != nil {
		if kinds := c.usageKinds.Load(); kinds != nil {
			return *kinds
		}
	}
	return []string{"session", "weekly"}
}

func readableAgentUsage(kinds []string, entry agentUsage) bool {
	return !slices.ContainsFunc(entry.Windows, func(window usageWindow) bool { return !slices.Contains(kinds, window.Kind) })
}

func (s *Server) listAgentUsage(c *client, kinds []string) []agentUsage {
	if kinds == nil {
		kinds = c.readableUsageKinds()
	} else if c != nil {
		c.usageKinds.Store(&kinds)
	}
	s.agentUsage.mu.RLock()
	defer s.agentUsage.mu.RUnlock()
	readable := make([]agentUsage, 0, len(s.agentUsage.list))
	for _, entry := range s.agentUsage.list {
		if readableAgentUsage(kinds, entry) {
			readable = append(readable, entry)
		}
	}
	return readable
}

func (s *Server) scheduledQuota(agent, account string, now int64) (tightest *usageWindow, spare bool, readAt int64) {
	s.agentUsage.mu.RLock()
	usage := s.agentUsage.list[accountUsageKey(agent, account)]
	s.agentUsage.mu.RUnlock()
	for _, window := range usage.Windows {
		if window.Model == nil && (window.ResetsAt == nil || *window.ResetsAt > now) &&
			(tightest == nil || window.UsedPercent > tightest.UsedPercent) {
			tightest = &window
		}
	}
	recent := int64((30 * time.Minute) / time.Millisecond)
	fresh := usage.Status == "ok" && usage.UpdatedAt != 0 && now-usage.UpdatedAt <= recent
	return tightest, fresh && tightest != nil && tightest.UsedPercent < 60 && now-usage.refilledAt >= recent, usage.UpdatedAt
}

func (s *Server) scheduleUsesModelProvider(ctx context.Context, run store.ScheduledRun, target scheduledTarget) (bool, error) {
	var conversationID string
	switch target.Kind {
	case "task":
		task, err := s.db.Task(ctx, target.TaskID)
		if err != nil {
			if rejectionReason(err) == "task-not-found" {
				return false, nil
			}
			return false, err
		}
		if task.ConversationID == nil {
			var options taskChatOptions
			_ = json.Unmarshal(task.Launch, &options)
			return s.resolveDefaultModel(derefText(task.Agent), options).ModelProvider != nil, nil
		}
		conversationID = *task.ConversationID
	case "routine":
		if run.ConversationID == nil {
			routine, err := s.db.Routine(ctx, target.RoutineID)
			if rejectionReason(err) == "routine-not-found" {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			var configured routineTarget
			_ = json.Unmarshal(routine.Target, &configured)
			return s.resolveDefaultModel(run.Agent, taskChatOptions{Model: configured.Model, ModelProvider: configured.ModelProvider}).ModelProvider != nil, nil
		}
		conversationID = *run.ConversationID
	default:
		conversationID = target.ConversationID
	}
	conversation, err := s.db.Conversation(ctx, conversationID)
	if rejectionReason(err) == "conversation-not-found" {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, route, _ := s.providerForConversation(ctx, conversation)
	return route != nil && route.Reason != "agent-unsupported", nil
}
