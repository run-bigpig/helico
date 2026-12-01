package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"time"

	"helico/internal/agents/accounts"
	"helico/internal/store"
)

func (s *Server) startUsageAutomation() {
	controller := &s.usageAutomation
	controller.stopMu.Lock()
	defer controller.stopMu.Unlock()
	if controller.done != nil || s.ctx.Err() != nil {
		return
	}
	controller.done = make(chan struct{})
	controller.nextRead = make(map[accounts.Ref]time.Time)
	go func() {
		defer close(controller.done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case now := <-ticker.C:
				if err := s.runUsageAutomation(s.ctx, now); err != nil && s.ctx.Err() == nil {
					log.Printf("Quota automation: %v", err)
				}
			}
		}
	}()
}

func (s *Server) runUsageAutomation(ctx context.Context, now time.Time) error {
	policies, err := s.db.UsageAutomationPolicies(ctx)
	if err != nil {
		return err
	}
	if s.usageAutomation.nextRead == nil {
		s.usageAutomation.nextRead = make(map[accounts.Ref]time.Time)
	}
	for _, policy := range policies {
		if len(policy.Daily) == 0 && !policy.AfterReset && !policy.ExpiringReset ||
			policy.Agent != "codex" && policy.Agent != "claude" {
			continue
		}
		ref := accounts.Ref{Agent: policy.Agent, ID: policy.Account}
		if s.usageAutomation.nextRead[ref].After(now) {
			continue
		}
		s.usageAutomation.nextRead[ref] = now.Add(5 * time.Minute)
		err := s.withUsageAccount(ctx, ref, func() error {
			return s.runUsagePolicy(ctx, ref, now)
		})
		if err != nil && ctx.Err() == nil {
			log.Printf("Quota automation for %s/%s: %v", ref.Agent, ref.ID, err)
		}
	}
	return s.db.PruneUsageAutomation(ctx, now.Add(-90*24*time.Hour).UnixMilli())
}

func (s *Server) runUsagePolicy(ctx context.Context, ref accounts.Ref, at time.Time) error {
	policy, found, err := s.currentUsagePolicy(ctx, ref)
	if err != nil || !found {
		return err
	}
	account, found := s.usageAutomationAccount(ref)
	if !found {
		return nil
	}
	if ref.Agent == "codex" {
		auth, signedIn := s.usageCreditCredentials(ref)
		if !signedIn || !codexPolicyMatches(policy, auth) {
			return nil
		}
	} else {
		signedIn, identity := s.readAccountIdentity(ctx, account.Account)
		if signedIn == nil || !*signedIn || !sameText(identity, policy.Identity) {
			return nil
		}
	}
	s.refreshManagedAccountUsage(ctx, account.Account, true)
	reading := s.rawAccountUsage(ref)
	now := at.UnixMilli()
	if reading.Status != "ok" || now-reading.UpdatedAt > (30*time.Minute).Milliseconds() {
		return nil
	}
	actions, err := s.db.AccountUsageActions(ctx, ref.Agent, ref.ID)
	if err != nil {
		return err
	}
	if policy.ExpiringReset && ref.Agent == "codex" {
		if err := s.redeemExpiringCredit(ctx, ref, policy, reading, now); err != nil {
			log.Printf("Expiring quota reset: %v", err)
		}
		reading = s.rawAccountUsage(ref)
	}
	return s.runScheduledWarmup(ctx, ref, policy, reading, actions, at)
}

func (s *Server) currentUsagePolicy(ctx context.Context, ref accounts.Ref) (store.SavedUsageAutomationPolicy, bool, error) {
	policy, err := s.db.UsageAutomationPolicy(ctx, ref.Agent, ref.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return policy, false, nil
	}
	return policy, policy.Identity != nil && policy.Agent == ref.Agent && policy.Account == ref.ID, err
}

func codexPolicyMatches(policy store.SavedUsageAutomationPolicy, auth codexUsageCredentials) bool {
	return policy.Identity != nil && sameText(policy.Identity, auth.email()) &&
		(policy.AccountID == "" || policy.AccountID == auth.AccountID)
}

func (s *Server) rawAccountUsage(ref accounts.Ref) agentUsage {
	s.agentUsage.mu.RLock()
	defer s.agentUsage.mu.RUnlock()
	return s.agentUsage.list[accountUsageKey(ref.Agent, ref.ID)]
}

func (s *Server) redeemExpiringCredit(ctx context.Context, ref accounts.Ref, policy store.SavedUsageAutomationPolicy, reading agentUsage, now int64) error {
	if reading.ResetCredits == nil || !reading.ResetCredits.Usable || reading.ResetCredits.Available <= 0 {
		return nil
	}
	for _, credit := range reading.ResetCredits.Credits {
		if credit.ID == "" || credit.ExpiresAt == nil || *credit.ExpiresAt <= now || *credit.ExpiresAt-now > (24*time.Hour).Milliseconds() {
			continue
		}
		if !slices.ContainsFunc(reading.Windows, func(window usageWindow) bool {
			return window.UsedPercent > 0 && slices.Contains(credit.Clears, window.Kind) && (window.ResetsAt == nil || *window.ResetsAt > now)
		}) {
			return nil
		}
		id := fmt.Sprintf("expiring/%s/%s/%s", ref.Agent, ref.ID, credit.ID)
		return s.tryAutomaticCredit(ctx, ref, policy, "expiring", id, credit.ID, now, *credit.ExpiresAt)
	}
	return nil
}

func (s *Server) ensureWeeklyQuota(ctx context.Context, ref accounts.Ref) error {
	if ref.Agent != "codex" || s.effectiveAccount(ref.Agent, nil) != ref.ID || s.switchFromAccount(ref.Agent, "") != "" {
		return nil
	}
	return s.withUsageAccount(ctx, ref, func() error {
		policy, found, err := s.currentUsagePolicy(ctx, ref)
		if err != nil || !found || !policy.WeekReset {
			return err
		}
		account, found := s.usageAutomationAccount(ref)
		if !found {
			return nil
		}
		auth, signedIn := s.usageCreditCredentials(ref)
		if !signedIn || !codexPolicyMatches(policy, auth) {
			return nil
		}
		if ref.ID == "default" {
			s.refreshCodexUsage(ctx)
		} else {
			s.refreshManagedAccountUsage(ctx, account.Account, false)
		}
		if s.effectiveAccount(ref.Agent, nil) != ref.ID || s.switchFromAccount(ref.Agent, "") != "" {
			return nil
		}
		reading, now := s.rawAccountUsage(ref), time.Now().UnixMilli()
		if reading.Status != "ok" || reading.ResetCredits == nil || !reading.ResetCredits.Usable || reading.ResetCredits.Available <= 0 {
			return nil
		}
		week := slices.IndexFunc(reading.Windows, func(window usageWindow) bool {
			return window.Kind == "weekly" && window.Model == nil && window.UsedPercent >= 100 && window.ResetsAt != nil && *window.ResetsAt > now
		})
		if week < 0 {
			return nil
		}
		actions, err := s.db.AccountUsageActions(ctx, ref.Agent, ref.ID)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(actions, func(action store.UsageAutomationAction) bool {
			return action.Kind == "week" && action.State == "completed" && action.Until > now
		}) {
			return nil
		}
		for _, credit := range reading.ResetCredits.Credits {
			if credit.ID != "" && (credit.ExpiresAt == nil || *credit.ExpiresAt > now) {
				until := *reading.Windows[week].ResetsAt
				id := fmt.Sprintf("week/%s/%s/%d", ref.Agent, ref.ID, until)
				return s.tryAutomaticCredit(ctx, ref, policy, "week", id, credit.ID, now, until)
			}
		}
		return nil
	})
}

func (s *Server) tryAutomaticCredit(ctx context.Context, ref accounts.Ref, policy store.SavedUsageAutomationPolicy, kind, id, credit string, now, until int64) error {
	action, err := s.usageAction(ctx, ref, kind, id, until)
	if err != nil || action.State == "completed" || action.Attempts >= 3 || action.Next > now ||
		!sameText(action.Identity, policy.Identity) || policy.AccountID != "" && action.AccountID != "" && action.AccountID != policy.AccountID {
		return err
	}
	if action.Credit == "" {
		action.Credit = credit
	}
	if action.AccountID == "" {
		action.AccountID = policy.AccountID
	}
	_, err = s.spendUsageCredit(ctx, action)
	return err
}

func dailyWarmupSlot(daily []string, local time.Time) (slot string, nextMinutes int) {
	current := local.Hour()*60 + local.Minute()
	nextMinutes = 1440
	for _, candidate := range daily {
		if !dailyUsageTime.MatchString(candidate) {
			continue
		}
		hour, _ := strconv.Atoi(candidate[:2])
		minute, _ := strconv.Atoi(candidate[3:])
		late := current - (hour*60 + minute)
		if late >= 0 && late <= 60 && candidate > slot {
			slot = candidate
		}
		next := (1440 - late) % 1440
		if next > 0 {
			nextMinutes = min(nextMinutes, next)
		}
	}
	if slot != "" {
		slot = local.Format("2006-01-02") + "/" + slot
	}
	return slot, nextMinutes
}

func idleUsageWindow(window usageWindow, now int64) bool {
	return window.ResetsAt != nil && (*window.ResetsAt <= now ||
		window.UsedPercent == 0 && *window.ResetsAt >= now+(time.Duration(window.WindowMinutes)*time.Minute-10*time.Minute).Milliseconds())
}
