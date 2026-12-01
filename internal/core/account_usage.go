package core

import (
	"context"
	"log"
	"maps"
	"slices"
	"time"

	"helico/internal/agents/accounts"
)

func (s *Server) refreshManagedAccountUsage(ctx context.Context, account accounts.Account, force bool) {
	if account.ID == "default" {
		if !force {
			return
		}
		switch account.Agent {
		case "claude":
			s.agentUsage.claude.mu.Lock()
			s.agentUsage.claude.lastRefresh = time.Time{}
			s.agentUsage.claude.mu.Unlock()
			s.refreshClaudeUsage(ctx)
		case "codex":
			s.agentUsage.refreshMu.Lock()
			s.agentUsage.lastRefresh = time.Time{}
			s.agentUsage.refreshMu.Unlock()
			s.refreshCodexUsage(ctx)
		}
		return
	}
	if account.Agent != "claude" && account.Agent != "codex" {
		return
	}
	ref := accounts.Ref{Agent: account.Agent, ID: account.ID}
	s.accounts.mu.Lock()
	_, exists := s.loadAccountsLocked().Find(ref)
	now := time.Now()
	if !exists || ctx.Err() != nil || !force && now.Sub(s.accounts.lastRead[ref]) < 30*time.Second {
		s.accounts.mu.Unlock()
		return
	}
	s.accounts.lastRead[ref] = now
	s.accounts.mu.Unlock()
	home := s.accountHomes().Path(account.Agent, account.ID)
	if s.accountHomes().Check(home, false) != nil {
		return
	}
	reading := agentUsage{Agent: account.Agent, Account: account.ID, Status: "signed-out", Windows: []usageWindow{}, UpdatedAt: now.UnixMilli()}
	switch account.Agent {
	case "codex":
		if auth, ok := codexUsageToken(home); ok {
			request, cancel := context.WithTimeout(ctx, 12*time.Second)
			defer cancel()
			reading = readCodexUsage(request, s.agentUsage.transport, auth, now.UnixMilli())
			reading.Account = account.ID
		}
	case "claude":
		if auth, ok := readClaudeUsageCredentialsAt(ctx, s.home, home); ok {
			reading.Status = "ok"
			s.agentUsage.claude.mu.Lock()
			version := s.agentUsage.claude.version
			s.agentUsage.claude.mu.Unlock()
			if version == "" {
				version = "2.1.0"
			}
			reading = readClaudeUsage(ctx, s.agentUsage.transport, auth, version, reading)
		} else if signedIn, _ := s.readAccountIdentity(ctx, account); signedIn != nil && *signedIn {
			reading.Status = "ok"
		}
	}
	if ctx.Err() == nil {
		s.updateAgentUsage(reading, false)
	}
}

func (s *Server) observeAccountUsageLocked(ref accounts.Ref, reading agentUsage) {
	file := s.loadAccountsLocked()
	account, found := file.Find(ref)
	if !found {
		return
	}
	changed := false
	if reading.Status != "error" {
		signedIn := reading.Status == "ok"
		if signedIn != s.accounts.signedIn[ref] {
			s.accounts.signedIn[ref] = signedIn
			changed = true
		}
	}
	if reading.Plan != nil && *reading.Plan != "" && !sameText(reading.Plan, account.Plan) {
		next := *file
		next.Accounts = slices.Clone(file.Accounts)
		account.Plan = reading.Plan
		next.Upsert(account)
		if err := s.saveAccountsLocked(next); err == nil {
			changed = true
		}
	}
	if changed {
		s.publishAccountsLocked()
	}
	s.switchFromAccountLocked(ref.Agent, "", time.Now().UnixMilli())
}

func (s *Server) switchFromAccount(agent, spent string) string {
	s.accounts.mu.Lock()
	defer s.accounts.mu.Unlock()
	return s.switchFromAccountLocked(agent, spent, time.Now().UnixMilli())
}

func (s *Server) switchFromAccountLocked(agent, spent string, now int64) string {
	file := s.loadAccountsLocked()
	if !file.AutoSwitch || !accounts.Supports(agent) {
		return ""
	}
	current := file.ActiveOf(agent)
	currentRank, _ := s.accountQuotaRank(agent, current, now)
	if spent == "" {
		if currentRank != 3 {
			return ""
		}
		spent = current
	} else if current != spent && currentRank != 3 {
		return current
	}
	best, bestRank, bestUsed := "", 3, 0.0
	for _, account := range file.View(s.accounts.signedIn).Accounts {
		if account.Agent != agent || account.ID == spent || !account.SignedIn {
			continue
		}
		rank, used := s.accountQuotaRank(agent, account.ID, now)
		if rank < bestRank || rank == bestRank && used < bestUsed {
			best, bestRank, bestUsed = account.ID, rank, used
		}
	}
	if best == "" {
		return ""
	}
	next := *file
	next.Active = maps.Clone(file.Active)
	next.Active[agent] = best
	if err := s.saveAccountsLocked(next); err != nil {
		log.Printf("Save active Agent account: %v", err)
		return ""
	}
	s.publishAccountsLocked()
	return best
}

func (s *Server) accountQuotaRank(agent, id string, now int64) (int, float64) {
	window, _, _ := s.scheduledQuota(agent, id, now)
	switch {
	case window == nil:
		return 2, 0
	case window.UsedPercent >= 100:
		return 3, window.UsedPercent
	case window.UsedPercent >= 80:
		return 1, window.UsedPercent
	default:
		return 0, window.UsedPercent
	}
}

func (s *Server) accountForScheduledRun(ctx context.Context, agent string, target scheduledTarget) *string {
	if !accounts.Supports(agent) || target.ConversationID == "" {
		return nil
	}
	conversation, err := s.db.Conversation(ctx, target.ConversationID)
	if err != nil {
		return nil
	}
	if conversation.SessionID != nil && target.Kind != "resume" {
		if value, ok := s.chatSessions.Load(*conversation.SessionID); ok {
			return new(stageAccount(value.(*chatSession)))
		}
	}
	return conversation.ChatOptions.Account
}

func (s *Server) refreshScheduledAccount(ctx context.Context, agent, id string) {
	s.accounts.mu.Lock()
	account, found := s.loadAccountsLocked().Find(accounts.Ref{Agent: agent, ID: id})
	s.accounts.mu.Unlock()
	if found {
		s.refreshManagedAccountUsage(ctx, account, false)
	}
}
