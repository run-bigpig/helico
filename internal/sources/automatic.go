package sources

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"helico/internal/protocol"
	"helico/internal/store"
)

type AutoInvestigationSummary struct {
	BaselineReady     bool    `json:"baselineReady"`
	Today             int     `json:"today"`
	Queued            int     `json:"queued"`
	Reason            *string `json:"reason"`
	Message           *string `json:"message"`
	ResetsAt          int64   `json:"resetsAt"`
	PossiblyTruncated bool    `json:"possiblyTruncated"`
}

type AutoInvestigationInfo struct {
	Config  store.InvestigationConfig `json:"config"`
	Summary AutoInvestigationSummary  `json:"summary"`
}

type AutoInvestigationPage struct {
	Items      []store.InvestigationRunInfo `json:"items"`
	NextCursor *string                      `json:"nextCursor"`
}

type AutomaticObservation struct {
	Found     bool
	CreatedAt int64
	Preparing bool
	Active    bool
	Awaiting  bool
	Idle      bool
	Receipt   string
	Problem   *protocol.RPCError
}

type automaticSnapshot struct {
	ctx     context.Context
	ref     Ref
	binding string
	scope   string
	issues  []protocol.SourceIssue
	handled store.SourceIssueRelations
}

func (snapshot automaticSnapshot) active(key string) bool {
	return snapshot.handled.Imported[key] || snapshot.handled.Dismissed[key] || snapshot.handled.Conversations[key] != ""
}

type AutomaticInvestigations struct {
	ctx      context.Context
	service  *Service
	db       *store.Store
	validate func(store.InvestigationConfig) error
	launch   func(context.Context, store.InvestigationRun) error
	observe  func(context.Context, store.InvestigationRun) AutomaticObservation
	changed  func(Ref, AutoInvestigationInfo, *store.InvestigationRunInfo)
	wake     chan struct{}
	inboxes  sync.Map
	mu       sync.Mutex
	last     Ref
}

func NewAutomaticInvestigations(ctx context.Context, service *Service, db *store.Store,
	validate func(store.InvestigationConfig) error,
	launch func(context.Context, store.InvestigationRun) error,
	observe func(context.Context, store.InvestigationRun) AutomaticObservation,
	changed func(Ref, AutoInvestigationInfo, *store.InvestigationRunInfo)) *AutomaticInvestigations {
	automatic := &AutomaticInvestigations{
		ctx: ctx, service: service, db: db, validate: validate, launch: launch, observe: observe,
		changed: changed, wake: make(chan struct{}, 1),
	}
	service.automatic = automatic
	return automatic
}

func (automatic *AutomaticInvestigations) Changed() {
	select {
	case automatic.wake <- struct{}{}:
	default:
	}
}

func (automatic *AutomaticInvestigations) Run() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	automatic.Changed()
	for {
		select {
		case <-automatic.ctx.Done():
			return
		case <-ticker.C:
		case <-automatic.wake:
		}
		if err := automatic.pass(automatic.ctx); err != nil && automatic.ctx.Err() == nil {
			log.Printf("Automatic source investigation: %v", err)
		}
		automatic.inboxes.Range(func(key, _ any) bool {
			automatic.inboxes.Delete(key)
			automatic.service.NotifyInbox(key.(Ref))
			return automatic.ctx.Err() == nil
		})
	}
}

func (automatic *AutomaticInvestigations) snapshot(ctx context.Context, ref Ref) *automaticSnapshot {
	connection, err := automatic.service.requireSource(ctx, ref)
	if err != nil {
		return nil
	}
	automatic.service.mu.Lock()
	healthy := connection.state.ctx.Err() == nil && connection.state.refreshedAt != nil && connection.state.problem == nil
	issues := connection.state.found
	automatic.service.mu.Unlock()
	if !healthy {
		return nil
	}
	handled, err := automatic.db.SourceIssueRelations(ctx, ref.Provider, ref.Instance)
	if err != nil {
		return nil
	}
	settings := make([][2]string, 0, len(connection.settings))
	for _, key := range slices.Sorted(maps.Keys(connection.settings)) {
		settings = append(settings, [2]string{key, connection.settings[key]})
	}
	return &automaticSnapshot{ctx: connection.state.ctx, ref: ref, binding: connectionBinding(ref, connection), scope: hashJSON(settings), issues: issues, handled: handled}
}

func defaultInvestigationConfig() store.InvestigationConfig {
	return store.InvestigationConfig{ProjectPaths: []string{}, DailyLimit: 10}
}

func (automatic *AutomaticInvestigations) Info(ctx context.Context, ref Ref) AutoInvestigationInfo {
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	tomorrow := today.AddDate(0, 0, 1)
	config := defaultInvestigationConfig()
	summary := AutoInvestigationSummary{ResetsAt: tomorrow.UnixMilli()}
	setting, err := automatic.db.InvestigationSetting(ctx, ref.Provider, ref.Instance)
	if err == nil && setting != nil {
		config = setting.Config
		summary.BaselineReady = setting.BaselineReady
		summary.PossiblyTruncated = setting.PossiblyTruncated
		summary.Reason, summary.Message = setting.Reason, setting.Message
	}
	summary.Today, summary.Queued, _ = automatic.db.InvestigationCounts(ctx, ref.Provider+"/"+ref.Instance, today.UnixMilli(), tomorrow.UnixMilli())
	if summary.Reason == nil && config.Enabled && summary.Today >= config.DailyLimit {
		summary.Reason = textPointer("daily-limit")
	}
	return AutoInvestigationInfo{Config: config, Summary: summary}
}

func (automatic *AutomaticInvestigations) announce(ref Ref, run *store.InvestigationRun) {
	var public *store.InvestigationRunInfo
	if run != nil {
		public = &run.InvestigationRunInfo
	}
	automatic.changed(ref, automatic.Info(automatic.ctx, ref), public)
	automatic.inboxes.Store(ref, struct{}{})
	automatic.Changed()
}

func (automatic *AutomaticInvestigations) Save(ctx context.Context, ref Ref, config store.InvestigationConfig) error {
	if _, err := automatic.service.provider(ref.Provider); err != nil {
		return err
	}
	if config.Enabled {
		if config.Agent == nil || len(config.ProjectPaths) == 0 {
			return protocol.Reject("invalid-params", "请选择排查项目和 Agent")
		}
		if err := automatic.validate(config); err != nil {
			return err
		}
	}
	automatic.mu.Lock()
	previous, err := automatic.db.InvestigationSetting(ctx, ref.Provider, ref.Instance)
	if err == nil {
		setting := store.InvestigationSetting{Provider: ref.Provider, Instance: ref.Instance, Config: config}
		if previous != nil {
			setting.Binding, setting.Scope = previous.Binding, previous.Scope
			setting.BaselineReady = config.Enabled && previous.Config.Enabled && previous.BaselineReady
			setting.PossiblyTruncated = previous.PossiblyTruncated
		}
		err = automatic.db.SaveInvestigationSetting(ctx, setting, !config.Enabled)
	}
	automatic.mu.Unlock()
	if err != nil {
		return err
	}
	if config.Enabled {
		automatic.Accept(ctx, ref)
	}
	automatic.announce(ref, nil)
	automatic.Changed()
	return nil
}

func (automatic *AutomaticInvestigations) Accept(ctx context.Context, ref Ref) {
	setting, err := automatic.db.InvestigationSetting(ctx, ref.Provider, ref.Instance)
	if err != nil || setting == nil || !setting.Config.Enabled {
		return
	}
	snapshot := automatic.snapshot(ctx, ref)
	if snapshot == nil {
		return
	}
	automatic.mu.Lock()
	err = automatic.accept(ctx, *snapshot)
	automatic.mu.Unlock()
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("Discover source investigations: %v", err)
		}
		return
	}
	automatic.announce(ref, nil)
	automatic.Changed()
}

func (automatic *AutomaticInvestigations) accept(ctx context.Context, snapshot automaticSnapshot) error {
	if snapshot.ctx.Err() != nil {
		return nil
	}
	ref := snapshot.ref
	setting, err := automatic.db.InvestigationSetting(ctx, ref.Provider, ref.Instance)
	if err != nil || setting == nil || !setting.Config.Enabled {
		return err
	}
	baseline := !setting.BaselineReady || setting.Binding == nil || *setting.Binding != snapshot.binding ||
		setting.Scope == nil || *setting.Scope != snapshot.scope
	setting.BaselineReady = true
	setting.Binding, setting.Scope = &snapshot.binding, &snapshot.scope
	setting.Reason, setting.Message, setting.PossiblyTruncated = nil, nil, len(snapshot.issues) >= 200
	discovery := make([]store.InvestigationDiscovery, 0, len(snapshot.issues))
	now := time.Now().UnixMilli()
	for _, issue := range snapshot.issues {
		entry := store.InvestigationDiscovery{Issue: issue}
		if !baseline {
			run := store.InvestigationRun{
				InvestigationRunInfo: store.InvestigationRunInfo{
					ID: uuid.NewString(), Provider: ref.Provider, Instance: ref.Instance, Key: issue.Key,
					Title: issue.Title, URL: issue.URL, Status: "queued", CreatedAt: now, UpdatedAt: now,
				}, Binding: snapshot.binding, Scope: snapshot.scope, Aliases: []string{},
			}
			if snapshot.active(issue.Key) {
				run.Status = "skipped"
				run.Reason = textPointer("already-handled")
			}
			entry.Run = &run
		}
		discovery = append(discovery, entry)
	}
	return automatic.db.AcceptInvestigationDiscovery(ctx, *setting, snapshot.binding, baseline, discovery)
}

func (automatic *AutomaticInvestigations) Reset(ref Ref) {
	ctx := automatic.ctx
	automatic.mu.Lock()
	setting, err := automatic.db.InvestigationSetting(ctx, ref.Provider, ref.Instance)
	if err == nil && setting != nil {
		setting.BaselineReady, setting.Reason, setting.Message = false, nil, nil
		err = automatic.db.SaveInvestigationSetting(ctx, *setting, true)
	}
	automatic.mu.Unlock()
	if err != nil && ctx.Err() == nil {
		log.Printf("Reset automatic investigation baseline: %v", err)
	}
	if setting != nil {
		automatic.announce(ref, nil)
		automatic.Changed()
	}
}

func textPointer(value string) *string { return &value }

func (automatic *AutomaticInvestigations) Issue(ctx context.Context, ref Ref, key string) json.RawMessage {
	setting, err := automatic.db.InvestigationSetting(ctx, ref.Provider, ref.Instance)
	if err != nil || setting == nil || setting.Binding == nil {
		return nil
	}
	run, err := automatic.db.InvestigationByIssue(ctx, *setting.Binding, key)
	if err != nil || run == nil {
		return nil
	}
	value, _ := json.Marshal(run.InvestigationRunInfo)
	return value
}

func (automatic *AutomaticInvestigations) List(ctx context.Context, ref Ref, cursor *string, limit int) (AutoInvestigationPage, error) {
	runs, err := automatic.db.InvestigationRuns(ctx, ref.Provider+"/"+ref.Instance, false)
	if err != nil {
		return AutoInvestigationPage{}, err
	}
	start := 0
	if cursor != nil {
		start = 1 + slices.IndexFunc(runs, func(run store.InvestigationRun) bool { return run.ID == *cursor })
		if start == 0 {
			return AutoInvestigationPage{}, protocol.Reject("invalid-params", "Invalid investigation cursor")
		}
	}
	end := min(start+limit, len(runs))
	page := AutoInvestigationPage{Items: make([]store.InvestigationRunInfo, 0, end-start)}
	for _, run := range runs[start:end] {
		page.Items = append(page.Items, run.InvestigationRunInfo)
	}
	if end < len(runs) {
		page.NextCursor = &runs[end-1].ID
	}
	return page, nil
}

func queuedInvestigation(status string) bool { return status == "queued" || status == "retry-wait" }
func activeInvestigation(status string) bool { return status == "preparing" || status == "running" }

func (automatic *AutomaticInvestigations) ChangeRun(ctx context.Context, id string, retry bool) (store.InvestigationRunInfo, error) {
	automatic.mu.Lock()
	run, err := automatic.updateRun(ctx, id, retry)
	automatic.mu.Unlock()
	if err != nil {
		return store.InvestigationRunInfo{}, err
	}
	automatic.announce(Ref{run.Provider, run.Instance}, run)
	automatic.Changed()
	return run.InvestigationRunInfo, nil
}

func (automatic *AutomaticInvestigations) updateRun(ctx context.Context, id string, retry bool) (*store.InvestigationRun, error) {
	run, err := automatic.db.InvestigationRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if run == nil {
		return nil, protocol.Reject("not-found", "排查记录不存在")
	}
	if retry {
		if !run.CanRetry || run.Submitted {
			return nil, protocol.Reject("invalid-params", "请打开会话继续处理")
		}
		setting, err := automatic.db.InvestigationSetting(ctx, run.Provider, run.Instance)
		if err != nil {
			return nil, err
		}
		if setting == nil || !setting.Config.Enabled || !setting.BaselineReady || setting.Binding == nil ||
			*setting.Binding != run.Binding || setting.Scope == nil || *setting.Scope != run.Scope {
			return nil, protocol.Reject("source-changed", "请检查来源和自动排查设置")
		}
		setting.Reason, setting.Message = nil, nil
		if err := automatic.db.SaveInvestigationSetting(ctx, *setting, false); err != nil {
			return nil, err
		}
		now := time.Now().UnixMilli()
		run.Status, run.Attempts, run.RetryAt = "retry-wait", 0, &now
		run.Reason, run.Message = nil, nil
	} else {
		if !queuedInvestigation(run.Status) {
			return nil, protocol.Reject("invalid-params", "只能取消尚未开始的排查")
		}
		run.Status, run.RetryAt = "cancelled", nil
	}
	run.CanRetry, run.UpdatedAt = false, time.Now().UnixMilli()
	return run, automatic.db.SaveInvestigationRun(ctx, *run)
}

func (automatic *AutomaticInvestigations) Guard(ctx context.Context, id, key string) error {
	run, err := automatic.db.InvestigationRun(ctx, id)
	if err != nil {
		return err
	}
	if run == nil {
		return protocol.Reject("investigation-cancelled", "自动排查已交接或取消")
	}
	snapshot := automatic.snapshot(ctx, Ref{run.Provider, run.Instance})
	automatic.mu.Lock()
	defer automatic.mu.Unlock()
	return automatic.guard(ctx, id, key, snapshot)
}

func (automatic *AutomaticInvestigations) RecoverImages(ctx context.Context, run store.InvestigationRun) bool {
	snapshot := automatic.snapshot(ctx, Ref{run.Provider, run.Instance})
	if snapshot == nil {
		return false
	}
	if run.Binding != snapshot.binding || run.Scope != snapshot.scope {
		automatic.ImagesPending(run.ID, false)
		return false
	}
	return true
}

func (automatic *AutomaticInvestigations) guard(ctx context.Context, id, key string, snapshot *automaticSnapshot) error {
	run, err := automatic.db.InvestigationRun(ctx, id)
	if err != nil {
		return err
	}
	if run == nil || !activeInvestigation(run.Status) {
		return protocol.Reject("investigation-cancelled", "自动排查已交接或取消")
	}
	setting, err := automatic.db.InvestigationSetting(ctx, run.Provider, run.Instance)
	if err != nil {
		return err
	}
	if snapshot == nil || snapshot.ctx.Err() != nil || run.Binding != snapshot.binding || run.Scope != snapshot.scope ||
		setting == nil || !setting.Config.Enabled || !setting.BaselineReady {
		return protocol.Reject("source-changed", "来源已改变，自动排查已停止")
	}
	if key != run.Key && !slices.Contains(run.Aliases, key) {
		return automatic.db.AliasInvestigation(ctx, *run, key)
	}
	return nil
}

func (automatic *AutomaticInvestigations) TakeOver(ctx context.Context, id string) error {
	automatic.mu.Lock()
	run, err := automatic.db.InvestigationRun(ctx, id)
	if err == nil && run != nil && run.ConversationID != nil && run.Status != "handed-over" {
		run.Status, run.CanRetry, run.RetryAt, run.UpdatedAt = "handed-over", false, nil, time.Now().UnixMilli()
		err = automatic.db.SaveInvestigationRun(ctx, *run)
	} else {
		run = nil
	}
	automatic.mu.Unlock()
	if err == nil && run != nil {
		automatic.announce(Ref{run.Provider, run.Instance}, run)
		automatic.Changed()
	}
	return err
}

func (automatic *AutomaticInvestigations) RecordFailure(id string, failure error) {
	if automatic.ctx.Err() != nil {
		return
	}
	var rejected *protocol.RPCError
	reason := "request-failed"
	if errors.As(failure, &rejected) && rejected.Data != nil {
		reason = rejected.Data.Reason
	}
	automatic.mu.Lock()
	run, err := automatic.db.InvestigationRun(automatic.ctx, id)
	if err == nil && run != nil && activeInvestigation(run.Status) {
		automatic.fail(run, reason, failure.Error())
		err = automatic.db.SaveInvestigationRun(automatic.ctx, *run)
	}
	automatic.mu.Unlock()
	if err != nil {
		log.Printf("Automatic investigation failure: %v", err)
	}
	if run != nil {
		automatic.announce(Ref{run.Provider, run.Instance}, run)
	}
	automatic.Changed()
}

func (automatic *AutomaticInvestigations) fail(run *store.InvestigationRun, reason, message string) {
	backoff := []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}
	fatal := []string{"invalid-configuration", "source-not-found", "source-forbidden", "source-invalid-key", "source-auth-failed",
		"source-bad-query", "source-not-configured", "missing-repo", "agent-unavailable", "chat-option-invalid", "model-provider-unavailable"}
	run.Status, run.Reason, run.Message, run.RetryAt = "failed", &reason, &message, nil
	run.CanRetry = !run.Submitted && reason != "delivery-uncertain"
	switch {
	case reason == "source-changed" || reason == "investigation-cancelled":
		run.Status, run.CanRetry = "cancelled", false
	case reason == "investigation-interrupted":
		at := time.Now().UnixMilli()
		run.Status, run.RetryAt, run.CanRetry = "retry-wait", &at, false
	case reason == "source-already-investigated":
		run.Status, run.Reason, run.CanRetry = "skipped", textPointer("already-handled"), false
	case run.CanRetry && !slices.Contains(fatal, reason) && run.Attempts <= len(backoff):
		at := time.Now().Add(backoff[max(0, run.Attempts-1)]).UnixMilli()
		run.Status, run.RetryAt, run.CanRetry = "retry-wait", &at, false
	}
	run.UpdatedAt = time.Now().UnixMilli()
}

func (automatic *AutomaticInvestigations) pass(ctx context.Context) error {
	active, err := automatic.db.InvestigationRuns(ctx, "", true)
	if err != nil {
		return err
	}
	for _, run := range active {
		observed := automatic.observe(ctx, run)
		automatic.mu.Lock()
		current, err := automatic.db.InvestigationRun(ctx, run.ID)
		if err == nil && current != nil && activeInvestigation(current.Status) && automatic.applyObservation(current, observed) {
			err = automatic.db.SaveInvestigationRun(ctx, *current)
		} else {
			current = nil
		}
		automatic.mu.Unlock()
		if err != nil {
			return err
		}
		if current != nil {
			automatic.announce(Ref{run.Provider, run.Instance}, current)
		}
	}
	active, err = automatic.db.InvestigationRuns(ctx, "", true)
	if err != nil || len(active) != 0 {
		return err
	}
	settings, err := automatic.db.InvestigationSettings(ctx)
	if err != nil {
		return err
	}
	last := slices.IndexFunc(settings, func(setting store.InvestigationSetting) bool {
		return setting.Provider == automatic.last.Provider && setting.Instance == automatic.last.Instance
	})
	ordered := append(slices.Clone(settings[last+1:]), settings[:last+1]...)
	for _, setting := range ordered {
		if !setting.Config.Enabled || !setting.BaselineReady {
			continue
		}
		ref := Ref{setting.Provider, setting.Instance}
		snapshot := automatic.snapshot(ctx, ref)
		if snapshot == nil {
			continue
		}
		run, err := automatic.claim(ctx, *snapshot)
		if err != nil {
			return err
		}
		if run == nil {
			continue
		}
		automatic.last = ref
		automatic.announce(ref, run)
		if err := automatic.launch(ctx, *run); err != nil {
			automatic.RecordFailure(run.ID, err)
		}
		return nil
	}
	return nil
}

func (automatic *AutomaticInvestigations) claim(ctx context.Context, snapshot automaticSnapshot) (*store.InvestigationRun, error) {
	automatic.mu.Lock()
	defer automatic.mu.Unlock()
	if snapshot.ctx.Err() != nil {
		return nil, nil
	}
	ref := snapshot.ref
	setting, err := automatic.db.InvestigationSetting(ctx, ref.Provider, ref.Instance)
	if err != nil || setting == nil || !setting.Config.Enabled || !setting.BaselineReady ||
		setting.Binding == nil || *setting.Binding != snapshot.binding || setting.Scope == nil || *setting.Scope != snapshot.scope {
		return nil, err
	}
	runs, err := automatic.db.InvestigationRuns(ctx, ref.Provider+"/"+ref.Instance, false)
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	for i := len(runs) - 1; i >= 0; i-- {
		run := runs[i]
		if !queuedInvestigation(run.Status) || run.RetryAt != nil && *run.RetryAt > now {
			continue
		}
		contains := slices.ContainsFunc(snapshot.issues, func(issue protocol.SourceIssue) bool {
			return issue.Key == run.Key || slices.Contains(run.Aliases, issue.Key)
		})
		if run.Binding != snapshot.binding || run.Scope != snapshot.scope || !contains || run.ConversationID == nil && snapshot.active(run.Key) {
			run.Status, run.Reason, run.RetryAt, run.UpdatedAt = "skipped", textPointer("already-handled"), nil, now
			if err := automatic.db.SaveInvestigationRun(ctx, run); err != nil {
				return nil, err
			}
			continue
		}
		if run.StartedAt == nil && automatic.Info(ctx, ref).Summary.Today >= setting.Config.DailyLimit {
			return nil, nil
		}
		config := setting.Config
		if run.Config != nil {
			config = *run.Config
		}
		if err := automatic.validate(config); err != nil {
			setting.Reason, setting.Message = textPointer("invalid-configuration"), textPointer(err.Error())
			return nil, automatic.db.SaveInvestigationSetting(ctx, *setting, false)
		}
		run.Status, run.Config, run.ConversationID = "preparing", &config, &run.ID
		run.Attempts++
		run.RetryAt, run.Reason, run.Message, run.CanRetry, run.UpdatedAt = nil, nil, nil, false, now
		return &run, automatic.db.SaveInvestigationRun(ctx, run)
	}
	return nil, nil
}

func (automatic *AutomaticInvestigations) applyObservation(run *store.InvestigationRun, observed AutomaticObservation) bool {
	now := time.Now().UnixMilli()
	stamp := false
	if observed.Found && run.StartedAt == nil {
		run.StartedAt, stamp = &observed.CreatedAt, true
	}
	if observed.Receipt == "uncertain" {
		automatic.fail(run, "delivery-uncertain", "首条指令的提交结果需要检查")
		return true
	}
	if observed.Problem != nil {
		reason := "request-failed"
		if observed.Problem.Data != nil {
			reason = observed.Problem.Data.Reason
		}
		automatic.fail(run, reason, observed.Problem.Error())
		return true
	}
	before, submitted := run.Status, run.Submitted
	switch {
	case !observed.Found:
		if run.StartedAt == nil {
			run.Status, run.RetryAt = "retry-wait", &now
		} else {
			run.Status, run.Reason, run.ConversationID = "cancelled", textPointer("conversation-deleted"), nil
		}
	case observed.Preparing:
	case observed.Receipt == "submitted" || run.Submitted:
		run.Submitted, run.Status = true, "running"
		switch {
		case observed.Awaiting:
			run.Status, run.Reason = "waiting-user", textPointer("user-input")
		case !observed.Active:
			run.Status, run.Reason = "failed", textPointer("agent-exited")
		case observed.Idle && !run.ImagesPending:
			run.Status, run.Reason = "completed", nil
		}
	default:
		run.Status, run.Reason, run.RetryAt = "retry-wait", textPointer("investigation-interrupted"), &now
	}
	if before != run.Status || submitted != run.Submitted || stamp {
		run.UpdatedAt = now
		return true
	}
	return false
}

func (automatic *AutomaticInvestigations) ActiveConversation(ctx context.Context, ref Ref, key string) string {
	setting, err := automatic.db.InvestigationSetting(ctx, ref.Provider, ref.Instance)
	if err != nil || setting == nil || setting.Binding == nil {
		return ""
	}
	run, err := automatic.db.InvestigationByIssue(ctx, *setting.Binding, key)
	if err == nil && run != nil && activeInvestigation(run.Status) && run.ConversationID != nil {
		return *run.ConversationID
	}
	return ""
}

func (automatic *AutomaticInvestigations) ImagesPending(id string, pending bool) {
	ctx := automatic.ctx
	automatic.mu.Lock()
	run, err := automatic.db.InvestigationRun(ctx, id)
	if err == nil && run != nil {
		run.ImagesPending = pending
		err = automatic.db.SaveInvestigationRun(ctx, *run)
	}
	automatic.mu.Unlock()
	if err != nil && ctx.Err() == nil {
		log.Printf("Record automatic investigation images: %v", err)
	}
	automatic.Changed()
}
