package core

import (
	"context"
	"errors"
	"log"
	"slices"
	"time"

	"github.com/google/uuid"

	"helico/internal/agents/accounts"
	"helico/internal/protocol"
	"helico/internal/schedule"
	"helico/internal/store"
)

func (s *Server) runSchedules() {
	defer close(s.schedules.done)
	ticker := time.NewTicker(schedule.Tick)
	defer ticker.Stop()
	for s.ctx.Err() == nil {
		if err := s.runDueSchedules(s.ctx); err != nil && s.ctx.Err() == nil {
			log.Printf("run scheduled work: %v", err)
		}
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		case <-s.schedules.wake:
		}
	}
}

func (s *Server) recoverScheduledClaims(ctx context.Context) error {
	runs, err := s.db.OpenScheduledRuns(ctx)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.Status != "starting" {
			continue
		}
		started, conversationID, err := s.scheduledDelivery(ctx, run)
		if err != nil {
			return err
		}
		runState := scheduledRunState(run).Recover(time.Now().UnixMilli(), started, conversationID)
		setScheduledRunState(&run, runState)
		if _, err := s.db.SaveScheduleState(ctx, run, "starting"); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) beginManualSchedule() error {
	s.schedules.mu.Lock()
	defer s.schedules.mu.Unlock()
	if err := s.ctx.Err(); err != nil {
		return err
	}
	s.schedules.manual.Add(1)
	return nil
}

func (s *Server) runScheduledNow(ctx context.Context, id string) (store.ScheduledRun, error) {
	if err := s.beginManualSchedule(); err != nil {
		return store.ScheduledRun{}, err
	}
	defer s.schedules.manual.Done()

	run, err := s.db.ScheduledRun(ctx, id)
	if err != nil {
		return run, err
	}
	if run.Status != "waiting" {
		return run, protocol.Reject("schedule-settled", "this run is no longer waiting")
	}
	target := scheduleTarget(run)
	if target.AfterDependencies {
		blocked, err := s.scheduledDependencies(ctx, target)
		if err != nil {
			return run, err
		}
		if blocked {
			return run, protocol.Reject("dependencies-unfinished", "dependencies-unfinished")
		}
	}
	run, claimed, err := s.db.ClaimSchedule(ctx, id, run.Agent, true)
	if err != nil {
		return run, err
	}
	if !claimed {
		return run, protocol.Reject("schedule-busy", "this run is already starting")
	}
	s.schedulesChanged()
	s.broadcastScheduledLimit(ctx, run)
	run, err = s.attemptScheduledRun(s.ctx, run)
	s.wakeSchedules()
	return run, err
}

func (s *Server) runDueSchedules(ctx context.Context) error {
	nowTime := time.Now()
	if err := s.reconcileRoutineRuns(ctx, nowTime.UnixMilli()); err != nil {
		return err
	}
	if err := s.advanceRoutines(ctx, nowTime); err != nil {
		return err
	}
	if err := s.syncArmedSchedules(ctx); err != nil {
		return err
	}
	runs, err := s.db.OpenScheduledRuns(ctx)
	if err != nil || len(runs) == 0 {
		return err
	}
	holders, err := s.db.RecentStartedSchedules(ctx, time.Now().Add(-24*time.Hour).UnixMilli())
	if err != nil {
		return err
	}
	held := make(map[string]string)
	for _, holder := range holders {
		conversation, err := s.db.Conversation(ctx, *holder.ConversationID)
		if err != nil {
			continue
		}
		if conversation.SessionID != nil {
			if _, err := s.readyDaemon(ctx); err != nil {
				return err
			}
			conversation, err = s.db.Conversation(ctx, conversation.ID)
			if err != nil {
				continue
			}
		}
		if view := s.conversationView(conversation); view.Chat != nil && view.Chat.Turn == "running" {
			held[holder.Agent] = holder.Title
		}
	}
	now := time.Now().UnixMilli()
	quotaRefreshed := make(map[string]bool)
	quotaChecked := make(map[string]bool)
	started := make(map[string]bool)
	for _, run := range runs {
		if run.Status != "waiting" {
			continue
		}
		target := scheduleTarget(run)
		agent, gone, err := s.scheduledAgent(ctx, run, target)
		if err != nil {
			return err
		}
		if gone != "" {
			setScheduledRunState(&run, scheduledRunState(run).Cancelled(time.Now().UnixMilli(), gone))
			if err := s.saveScheduleState(ctx, run, "waiting"); err != nil {
				return err
			}
			continue
		}
		if target.AfterDependencies {
			blocked, err := s.scheduledDependencies(ctx, target)
			if err != nil {
				return err
			}
			if blocked {
				continue
			}
		}
		routeRun := run
		routeRun.Agent = agent
		viaProvider, err := s.scheduleUsesModelProvider(ctx, routeRun, target)
		if err != nil {
			return err
		}
		account := s.effectiveAccount(agent, s.accountForScheduledRun(ctx, agent, target))
		quotaKey := accountUsageKey(agent, account)
		if !viaProvider && !quotaRefreshed[quotaKey] && s.agentUsagePolling() && (run.NotBefore == nil || *run.NotBefore <= float64(now)) {
			switch {
			case account != "default":
				s.refreshScheduledAccount(ctx, agent, account)
			case agent == "codex":
				s.refreshCodexUsage(ctx)
			case agent == "claude":
				s.refreshClaudeUsage(ctx)
			case agent == "zcode":
				s.refreshZCodeUsage(ctx)
			case agent == "gemini":
				s.refreshGeminiUsage(ctx)
			}
			quotaRefreshed[quotaKey] = true
			now = time.Now().UnixMilli()
		}
		quota := schedule.Quota{}
		if viaProvider {
			// A previously recorded subscription-quota hold no longer applies.
			quota = schedule.Quota{UsedPercent: new(0.0), ReadAt: now}
		} else {
			quota = s.scheduledQuotaObservation(agent, account, now)
		}
		timing := schedule.Timing{
			NotBefore: run.NotBefore, CheckAt: run.CheckAt, ResetsAt: run.ResetsAt,
			CreatedAt: run.CreatedAt, UpdatedAt: run.UpdatedAt, Resume: target.Kind == "resume", HasError: run.Error != nil,
		}
		if agent == "codex" && held[agent] == "" && !quotaChecked[quotaKey] && quota.Exhausted() &&
			(timing.IsQuotaDelay() || run.NotBefore == nil || *run.NotBefore <= float64(now)) {
			quotaChecked[quotaKey] = true
			if err := s.ensureWeeklyQuota(ctx, accounts.Ref{Agent: agent, ID: account}); err != nil && ctx.Err() == nil {
				log.Printf("Scheduled Codex quota check: %v", err)
			}
			account = s.effectiveAccount(agent, s.accountForScheduledRun(ctx, agent, target))
			now = time.Now().UnixMilli()
			quota = s.scheduledQuotaObservation(agent, account, now)
		}
		decision := timing.Decide(now, quota)
		if decision.ReleaseQuotaDelay {
			released, err := s.db.ReleaseConfirmedScheduleQuota(ctx, run)
			if err != nil {
				return err
			}
			if !released {
				continue
			}
			run.NotBefore, run.CheckAt = nil, nil
			s.schedulesChanged()
			s.broadcastScheduledLimit(ctx, run)
		}
		if decision.ClearQuotaWait {
			changed, err := s.db.ClearScheduleQuotaWait(ctx, run)
			if err != nil {
				return err
			}
			if changed {
				run.CheckAt, run.ResetsAt = nil, nil
				decision.Wait = false
				s.schedulesChanged()
				s.broadcastScheduledLimit(ctx, run)
			}
		}
		if decision.Wait {
			continue
		}
		if quota.Exhausted() {
			changed, err := s.db.DeferScheduleForQuota(ctx, run.ID, agent, quota.ResetsAt, quota.RecheckAt(now))
			if err != nil {
				return err
			}
			if changed {
				s.schedulesChanged()
				s.broadcastScheduledLimit(ctx, run)
			}
			continue
		}
		if holder, ok := held[agent]; ok && !quota.AllowsParallel(started[agent]) {
			if run.HeldBy == nil || *run.HeldBy != holder {
				run.HeldBy, run.Agent = &holder, agent
				if err := s.saveScheduleState(ctx, run, "waiting"); err != nil {
					return err
				}
			}
			continue
		}
		run, claimed, err := s.claimDueSchedule(ctx, run, target, agent)
		if err != nil {
			return err
		}
		if claimed {
			started[agent] = true
			held[agent] = run.Title
			s.schedulesChanged()
			s.broadcastScheduledLimit(ctx, run)
			if _, err := s.attemptScheduledRun(ctx, run); err != nil && ctx.Err() != nil {
				return ctx.Err()
			}
		}
	}
	return nil
}

func (s *Server) syncArmedSchedules(ctx context.Context) error {
	tasks, err := s.db.ArmedScheduleTasks(ctx)
	if err != nil || len(tasks) == 0 {
		return err
	}
	open, err := s.db.OpenScheduledRuns(ctx)
	if err != nil {
		return err
	}
	for _, task := range tasks {
		if len(task.DependsOn) == 0 || checkTaskSchedule(task) != nil {
			continue
		}
		if slices.ContainsFunc(open, func(run store.ScheduledRun) bool {
			target := scheduleTarget(run)
			return target.Kind == "task" && target.TaskID == task.ID
		}) {
			continue
		}
		target := scheduledTarget{Kind: "task", TaskID: task.ID, AfterDependencies: true}
		run := store.ScheduledRun{ID: uuid.NewString(), Target: encodeJSON(target), Title: task.Title, Agent: *task.Agent}
		if _, err := s.db.InsertSchedule(ctx, run, task.ID, ""); err != nil {
			if reason := rejectionReason(err); reason == "already-scheduled" || reason == "auto-run-cancelled" {
				continue
			}
			return err
		}
		s.schedulesChanged()
	}
	return nil
}

func (s *Server) scheduledAgent(ctx context.Context, run store.ScheduledRun, target scheduledTarget) (string, string, error) {
	switch target.Kind {
	case "task":
		task, err := s.db.Task(ctx, target.TaskID)
		switch {
		case rejectionReason(err) == "task-not-found":
			return "", "task-not-found", nil
		case err != nil:
			return "", "", err
		case task.Status != protocol.Pending:
			return "", "task-started", nil
		case task.Agent == nil:
			return "", "missing-agent", nil
		case target.AfterDependencies && (!task.AutoRun || len(task.DependsOn) == 0):
			return "", "auto-run-cancelled", nil
		default:
			return *task.Agent, "", nil
		}
	case "conversation", "resume":
		conversation, err := s.db.Conversation(ctx, target.ConversationID)
		if rejectionReason(err) == "conversation-not-found" {
			return "", "conversation-not-found", nil
		}
		if err != nil {
			return "", "", err
		}
		if target.Kind == "resume" {
			if run.Agent != conversation.Agent {
				return "", "agent-changed", nil
			}
			if conversation.TaskID != nil {
				task, err := s.db.Task(ctx, *conversation.TaskID)
				if err != nil {
					return "", "", err
				}
				if task.Status != protocol.Pending && task.Status != protocol.Running {
					return "", "task-finished", nil
				}
			}
		}
		if target.Plan != "" {
			answered, err := s.scheduledPlanAnswered(ctx, run, target)
			if answered || err != nil {
				return "", "plan-answered", err
			}
		}
		return conversation.Agent, "", nil
	case "routine":
		routine, err := s.db.Routine(ctx, target.RoutineID)
		if rejectionReason(err) == "routine-not-found" {
			return "", "routine-not-found", nil
		}
		if err != nil {
			return "", "", err
		}
		if !routine.Enabled {
			return "", "routine-paused", nil
		}
		conversation, err := s.db.Conversation(ctx, run.ID)
		if err == nil {
			return conversation.Agent, "", nil
		}
		if rejectionReason(err) != "conversation-not-found" {
			return "", "", err
		}
		return routineAgent(routine), "", nil
	default:
		return run.Agent, "", nil
	}
}

func (s *Server) scheduledDependencies(ctx context.Context, target scheduledTarget) (bool, error) {
	task, err := s.db.Task(ctx, target.TaskID)
	if err != nil {
		return false, err
	}
	dependencies, err := s.taskDependencies(ctx, task.DependsOn)
	if err != nil || unfinishedScheduleDependencies(dependencies) {
		return true, err
	}
	if task.ConversationID != nil {
		conversation, err := s.db.Conversation(ctx, *task.ConversationID)
		if err != nil {
			return false, err
		}
		view := s.conversationView(conversation)
		return view.Chat != nil && view.Chat.Turn == "running", nil
	}
	return false, nil
}

func (s *Server) attemptScheduledRun(ctx context.Context, run store.ScheduledRun) (store.ScheduledRun, error) {
	conversationID, err := s.fireScheduledRun(ctx, run)
	if ctx.Err() != nil {
		return run, ctx.Err()
	}
	now := time.Now()
	target := scheduleTarget(run)
	if err != nil && target.Kind != "task" {
		// The durable outgoing frame can precede a transport failure during delivery.
		// Reconcile it before deciding whether another attempt can safely send.
		started, deliveredIn, verifyErr := s.scheduledDelivery(ctx, run)
		if verifyErr != nil {
			return run, errors.Join(err, verifyErr)
		}
		if started {
			conversationID, err = deliveredIn, nil
		}
	}
	state := scheduledRunState(run)
	if err == nil {
		state = state.Delivered(now.UnixMilli(), conversationID)
	} else {
		state = state.Failed(now, target.AfterDependencies, rejectionReason(err), err)
	}
	setScheduledRunState(&run, state)
	saveErr := s.saveScheduleState(ctx, run, "starting")
	if saveErr != nil {
		log.Printf("settle scheduled run %s: %v", run.ID, saveErr)
	}
	return run, errors.Join(err, saveErr)
}

func scheduledRunState(run store.ScheduledRun) schedule.RunState {
	return schedule.RunState{
		Status: run.Status, ConversationID: run.ConversationID, Attempts: run.Attempts,
		Error: run.Error, SettledAt: run.SettledAt, CheckAt: run.CheckAt,
	}
}

func setScheduledRunState(run *store.ScheduledRun, state schedule.RunState) {
	run.Status, run.ConversationID, run.Attempts = state.Status, state.ConversationID, state.Attempts
	run.Error, run.SettledAt, run.CheckAt = state.Error, state.SettledAt, state.CheckAt
}

func (s *Server) scheduledQuotaObservation(agent, account string, now int64) schedule.Quota {
	window, spare, readAt := s.scheduledQuota(agent, account, now)
	quota := schedule.Quota{ReadAt: readAt, Spare: spare}
	if window != nil {
		quota.UsedPercent, quota.ResetsAt = &window.UsedPercent, window.ResetsAt
	}
	return quota
}
