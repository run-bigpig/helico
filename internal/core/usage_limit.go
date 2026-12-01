package core

import (
	"context"
	"encoding/json"
	"log"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"helico/internal/protocol"
	"helico/internal/store"
)

type usageLimitController struct {
	mu       sync.Mutex
	streaks  map[string]int
	actions  map[string]int
	notifyMu sync.Mutex
}

const automaticResumeStopped = "auto-continue-stopped"

func usageLimitRef(item chatItem) store.ScheduleLimitRef {
	stage, _ := item["stageId"].(string)
	id, _ := item["id"].(string)
	return store.ScheduleLimitRef{StageID: stage, ItemID: id}
}

func scheduledLimit(run store.ScheduledRun) (string, store.ScheduleLimitRef) {
	target := scheduleTarget(run)
	if target.Kind == "resume" {
		return target.ConversationID, store.ScheduleLimitRef{StageID: target.StageID, ItemID: target.ItemID}
	}
	var ref store.ScheduleLimitRef
	_ = json.Unmarshal(target.Resumes, &ref)
	return target.ConversationID, ref
}

func usageLimitCard(item chatItem, run *store.ScheduledRun) chatItem {
	card := maps.Clone(item)
	card["autoContinue"], card["status"], card["runId"] = false, "cancelled", nil
	card["continueAt"], card["continuedAt"], card["error"], card["switchedTo"] = nil, nil, nil, nil
	delete(card, "autoContinueStopped")
	if run == nil {
		return card
	}
	card["runId"] = run.ID
	if run.ResetsAt != nil {
		card["resetsAt"] = run.ResetsAt
	}
	if target := scheduleTarget(*run); target.Kind == "resume" && target.SwitchedTo != "" {
		card["switchedTo"] = target.SwitchedTo
	}
	switch run.Status {
	case "waiting":
		card["status"], card["autoContinue"], card["error"] = "waiting", true, run.Error
		var next float64
		if run.NotBefore != nil {
			next = *run.NotBefore
		}
		if run.CheckAt != nil {
			next = max(next, float64(*run.CheckAt))
		}
		if next > 0 {
			card["continueAt"] = next
		} else if run.ResetsAt != nil {
			card["continueAt"] = *run.ResetsAt + 5000
		}
	case "starting":
		card["status"], card["autoContinue"], card["error"] = "retrying", true, run.Error
	case "started":
		card["status"], card["autoContinue"], card["continuedAt"] = "continued", true, run.SettledAt
	case "failed":
		card["status"], card["error"] = "waiting", run.Error
	case "cancelled":
		if run.Error != nil && (*run.Error == "auto-continue-off" || *run.Error == automaticResumeStopped) {
			card["status"] = "waiting"
			if *run.Error == automaticResumeStopped {
				card["autoContinueStopped"] = true
			}
		}
	}
	return card
}

func (s *Server) decorateUsageLimits(ctx context.Context, id string, items []chatItem) []chatItem {
	for i, item := range items {
		if item["kind"] != "usageLimit" {
			continue
		}
		run, err := s.db.ScheduleForLimit(ctx, id, usageLimitRef(item))
		if err == nil {
			items[i] = usageLimitCard(item, run)
		}
	}
	return items
}

func (s *Server) beginLimitUserAction(id string) {
	s.usageLimits.mu.Lock()
	defer s.usageLimits.mu.Unlock()
	if s.usageLimits.actions == nil {
		s.usageLimits.actions = make(map[string]int)
	}
	s.usageLimits.actions[id]++
}

func (s *Server) endLimitUserAction(id string) {
	s.usageLimits.mu.Lock()
	s.usageLimits.actions[id]--
	if s.usageLimits.actions[id] == 0 {
		delete(s.usageLimits.actions, id)
	}
	s.usageLimits.mu.Unlock()
	s.wakeSchedules()
}

func (s *Server) claimDueSchedule(ctx context.Context, run store.ScheduledRun, target scheduledTarget, agent string) (store.ScheduledRun, bool, error) {
	if target.Kind == "resume" {
		s.usageLimits.mu.Lock()
		defer s.usageLimits.mu.Unlock()
		if s.usageLimits.actions[target.ConversationID] != 0 {
			return run, false, nil
		}
	}
	return s.db.ClaimSchedule(ctx, run.ID, agent, false)
}

func (s *Server) clearLimitStreak(id string) {
	s.usageLimits.mu.Lock()
	delete(s.usageLimits.streaks, id)
	s.usageLimits.mu.Unlock()
}

func (s *Server) observeUsageLimits(ctx context.Context, stage *chatSession, items []chatItem) {
	changed := false
	var superseded []store.ScheduledRun
	for _, item := range items {
		if item["kind"] == "turn" && item["state"] == "completed" {
			s.clearLimitStreak(stage.conversationID)
		}
		if item["kind"] != "usageLimit" || stage.chat.locked {
			continue
		}
		at, _ := item["at"].(int64)
		if time.Now().UnixMilli()-at >= (5*time.Minute).Milliseconds() || checkScheduledAgent(stage.chat.agent) != nil {
			continue
		}
		conversation, err := s.db.Conversation(ctx, stage.conversationID)
		if err != nil || checkConversationSchedule(conversation) != nil || conversation.Agent != stage.chat.agent {
			continue
		}
		input := s.limitResumeInput(conversation, item, stageAccount(stage))
		if !stage.usesModelProvider && conversation.ChatOptions.Account == nil && stage.account != "" {
			input.SwitchedTo = s.switchFromAccount(stage.chat.agent, stage.account)
		}
		s.usageLimits.mu.Lock()
		streak := s.usageLimits.streaks[conversation.ID] + 1
		if streak > 3 {
			input.Reason = automaticResumeStopped
		}
		_, earlier, written, err := s.db.PlanLimitResume(ctx, input)
		if err == nil && written {
			if s.usageLimits.streaks == nil {
				s.usageLimits.streaks = make(map[string]int)
			}
			s.usageLimits.streaks[conversation.ID] = streak
			changed = true
			superseded = append(superseded, earlier...)
		}
		s.usageLimits.mu.Unlock()
		if err != nil && ctx.Err() == nil {
			log.Printf("queue usage limit continuation: %v", err)
		}
	}
	s.usageLimits.notifyMu.Lock()
	s.broadcastChatItems(stage.conversationID, s.decorateUsageLimits(ctx, stage.conversationID, items))
	s.usageLimits.notifyMu.Unlock()
	if changed {
		s.schedulesChanged()
		for _, run := range superseded {
			s.broadcastScheduledLimit(ctx, run)
		}
		s.wakeSchedules()
	}
}

func (s *Server) limitResumeInput(conversation store.Conversation, item chatItem, account string) store.LimitResumeInput {
	at, _ := item["at"].(int64)
	input := store.LimitResumeInput{ID: uuid.NewString(), ConversationID: conversation.ID, Title: conversation.Title,
		Agent: conversation.Agent, Limit: usageLimitRef(item), ReportedAt: at}
	_ = json.Unmarshal(encodeJSON(item["resetsAt"]), &input.ResetsAt)
	if input.ResetsAt == nil {
		_, view, _ := s.modelProviderForStage(s.ctx, conversation.ModelProvider, conversation.ID, conversation.Agent, false)
		if view == nil || view.Reason != "served" {
			window, _, _ := s.scheduledQuota(input.Agent, account, time.Now().UnixMilli())
			if window != nil && window.UsedPercent >= 100 {
				input.ResetsAt = window.ResetsAt
			}
		}
	}
	return input
}

func (s *Server) broadcastScheduledLimit(ctx context.Context, run store.ScheduledRun) {
	id, ref := scheduledLimit(run)
	s.broadcastLimitCard(ctx, id, run.Agent, ref)
}

// Rebuild the item from its wire log. A daemon callback can hold the stage's
// lock while it schedules a retry or sees the preceding limit settle.
func (s *Server) broadcastLimitCard(ctx context.Context, id, agent string, ref store.ScheduleLimitRef) {
	if !scheduleUUID(id) || !scheduleUUID(ref.StageID) || ref.ItemID == "" {
		return
	}
	s.usageLimits.notifyMu.Lock()
	defer s.usageLimits.notifyMu.Unlock()
	driver := newChatDriver(agent, ref.StageID)
	if _, err := readChatLog(s.chatLog(id, ref.StageID), driver); err != nil {
		return
	}
	item := driver.items[ref.ItemID]
	if item["kind"] != "usageLimit" {
		return
	}
	current, err := s.db.ScheduleForLimit(ctx, id, ref)
	if err == nil {
		s.broadcastChatItems(id, []chatItem{usageLimitCard(item, current)})
	}
}

func (s *Server) usageLimitCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var input struct {
		ID string
		store.ScheduleLimitRef
		AutoContinue *bool
	}
	if json.Unmarshal(raw, &input) != nil || !scheduleUUID(input.ID) || !scheduleUUID(input.StageID) ||
		input.ItemID == "" || textLength(input.ItemID) > 300 ||
		method == "conversations.setUsageLimitAutoContinue" && input.AutoContinue == nil {
		return nil, invalid("expected conversation, stage and usage limit ids")
	}
	conversation, err := s.db.Conversation(ctx, input.ID)
	if err != nil {
		return nil, err
	}
	if err := checkConversationSchedule(conversation); err != nil {
		return nil, err
	}
	run, err := s.db.ScheduleForLimit(ctx, input.ID, input.ScheduleLimitRef)
	if err != nil {
		return nil, err
	}
	if method == "conversations.setUsageLimitAutoContinue" && !*input.AutoContinue {
		changed, err := s.db.DisableLimitResume(ctx, input.ID, input.ScheduleLimitRef)
		if changed {
			s.schedulesChanged()
			s.broadcastLimitCard(ctx, input.ID, conversation.Agent, input.ScheduleLimitRef)
			s.wakeSchedules()
		}
		return terminalOK, err
	}

	retry := method == "conversations.retryUsageLimit"
	if !retry && run != nil && (run.Status == "waiting" || run.Status == "starting") {
		return terminalOK, nil
	}
	if retry && (run == nil || run.Status == "starting") {
		return nil, protocol.Reject("usage-limit-busy", "this usage limit is already being retried or settled")
	}
	unticked := run != nil && run.Status == "cancelled" && run.Error != nil &&
		(*run.Error == "auto-continue-off" || *run.Error == automaticResumeStopped)
	if run != nil && (run.Status == "started" || retry && !unticked && run.Status != "waiting") {
		return nil, protocol.Reject("usage-limit-settled", "this usage limit is no longer waiting")
	}
	if run == nil || run.Status != "waiting" {
		item, err := s.findUsageLimitItem(ctx, input.ID, input.ScheduleLimitRef)
		if err != nil {
			return nil, err
		}
		request := s.limitResumeInput(conversation, item, s.effectiveAccount(conversation.Agent, conversation.ChatOptions.Account))
		request.Rearm, request.HoldForRetry = true, retry
		if retry {
			request.ResetsAt = run.ResetsAt
		}
		s.clearLimitStreak(input.ID)
		var earlier []store.ScheduledRun
		var changed bool
		run, earlier, changed, err = s.db.PlanLimitResume(ctx, request)
		if err != nil {
			return nil, err
		}
		if changed {
			s.schedulesChanged()
			for _, superseded := range earlier {
				s.broadcastScheduledLimit(ctx, superseded)
			}
			s.broadcastLimitCard(ctx, input.ID, conversation.Agent, input.ScheduleLimitRef)
			if !retry {
				s.wakeSchedules()
			}
		}
	}
	if retry {
		if _, err := s.runScheduledNow(ctx, run.ID); err != nil {
			switch rejectionReason(err) {
			case "schedule-busy", "schedule-settled":
				return nil, protocol.Reject("usage-limit-busy", err.Error())
			default:
				return nil, protocol.Reject("usage-limit-retry-failed", err.Error())
			}
		}
	}
	return terminalOK, nil
}

func (s *Server) findUsageLimitItem(ctx context.Context, id string, ref store.ScheduleLimitRef) (chatItem, error) {
	stages, err := s.db.Stages(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, stage := range stages {
		if stage.ID != ref.StageID {
			continue
		}
		items, err := s.stageChatItems(ctx, stage)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if item["kind"] == "usageLimit" && item["id"] == ref.ItemID {
				return item, nil
			}
		}
	}
	return nil, protocol.Reject("usage-limit-not-found", "no such usage limit in this conversation")
}

func isCodexUsageLimit(info json.RawMessage) bool {
	return strings.TrimSpace(string(info)) == `"usageLimitExceeded"`
}
