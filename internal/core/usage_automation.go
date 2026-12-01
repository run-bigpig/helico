package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/google/uuid"

	"helico/internal/agents/accounts"
	"helico/internal/protocol"
	"helico/internal/store"
)

var dailyUsageTime = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

type usageAutomationController struct {
	locks    sync.Map
	stopMu   sync.Mutex
	active   sync.WaitGroup
	done     chan struct{}
	nextRead map[accounts.Ref]time.Time
}

func (controller *usageAutomationController) wait() {
	controller.stopMu.Lock()
	automationDone := controller.done
	controller.stopMu.Unlock()
	if automationDone != nil {
		<-automationDone
	}
	controller.active.Wait()
}

type usagePolicyView struct {
	store.UsageAutomationPolicy
	Paused bool `json:"paused"`
}

type usageAutomationState struct {
	Policies []usagePolicyView            `json:"policies"`
	Recent   []store.UsageAutomationEntry `json:"recent"`
}

type usageCreditOutcome struct {
	Outcome string `json:"outcome"`
}

func (s *Server) usageAutomationCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	fields, err := object(raw)
	if err != nil {
		return nil, invalid("expected quota automation parameters")
	}
	switch method {
	case "usage.configureAutomation":
		var policy store.UsageAutomationPolicy
		if json.Unmarshal(raw, &policy) != nil || !agentAccountID.MatchString(policy.Account) ||
			policy.Daily == nil || len(policy.Daily) > 12 || policy.TimeZone == "" || policy.TimeZone == "Local" {
			return nil, invalid("invalid quota automation policy")
		}
		for _, key := range []string{"afterReset", "weekReset", "expiringReset"} {
			var value *bool
			if json.Unmarshal(fields[key], &value) != nil || value == nil {
				return nil, invalid("invalid quota automation policy")
			}
		}
		if _, err := time.LoadLocation(policy.TimeZone); err != nil {
			return nil, invalid("invalid time zone")
		}
		if slices.ContainsFunc(policy.Daily, func(slot string) bool { return !dailyUsageTime.MatchString(slot) }) {
			return nil, invalid("invalid daily warmup time")
		}
		if policy.Agent != "codex" && policy.Agent != "claude" {
			return nil, protocol.Reject("warmup-unsupported", "该 Agent 不支持额度预热")
		}
		if policy.Agent != "codex" && (policy.WeekReset || policy.ExpiringReset) {
			return nil, protocol.Reject("reset-credit-unsupported", "该 Agent 不支持自动用卡")
		}
		ref := accounts.Ref{Agent: policy.Agent, ID: policy.Account}
		err := s.withUsageAccount(ctx, ref, func() error {
			account, found := s.usageAutomationAccount(ref)
			if !found {
				return protocol.Reject("account-not-found", "没有这个账号")
			}
			saved := store.SavedUsageAutomationPolicy{UsageAutomationPolicy: policy}
			if ref.Agent == "codex" {
				auth, _ := s.usageCreditCredentials(ref)
				saved.Identity, saved.AccountID = auth.email(), auth.AccountID
			} else {
				s.refreshAccountIdentity(ctx, account.Account)
				current, exists := s.usageAutomationAccount(ref)
				if exists && current.SignedIn {
					saved.Identity = current.Email
				}
			}
			return s.db.SaveUsageAutomationPolicy(ctx, saved)
		})
		if err != nil {
			return nil, err
		}
	case "usage.retryReset":
		var input struct{ ID string }
		if json.Unmarshal(raw, &input) != nil || input.ID == "" || textLength(input.ID) > 300 {
			return nil, invalid("invalid quota automation action")
		}
		action, err := s.db.UsageAutomationAction(ctx, input.ID)
		if errors.Is(err, sql.ErrNoRows) || action.Kind == "warmup" {
			return nil, protocol.Reject("reset-credit-not-found", "没有可重试的用卡操作")
		}
		if err != nil {
			return nil, err
		}
		ref := accounts.Ref{Agent: action.Agent, ID: action.Account}
		err = s.withUsageAccount(ctx, ref, func() error {
			current, err := s.db.UsageAutomationAction(s.ctx, input.ID)
			if err != nil {
				return err
			}
			_, err = s.spendUsageCredit(s.ctx, current)
			return err
		})
		if err != nil {
			return nil, err
		}
	case "usage.useResetCredit":
		var input struct {
			Agent, RequestID  string
			Account, CreditID *string
		}
		if json.Unmarshal(raw, &input) != nil || !slices.Contains(agentKinds, input.Agent) ||
			len(input.RequestID) != 36 || uuid.Validate(input.RequestID) != nil ||
			fields["account"] != nil && input.Account == nil || fields["creditId"] != nil && input.CreditID == nil ||
			input.Account != nil && !agentAccountID.MatchString(*input.Account) ||
			input.CreditID != nil && (*input.CreditID == "" || textLength(*input.CreditID) > 200) {
			return nil, invalid("invalid reset credit request")
		}
		if input.Agent != "codex" {
			return nil, protocol.Reject("reset-credit-unsupported", "该 Agent 的重置卡只能在它自己的应用里使用")
		}
		account := "default"
		if input.Account != nil {
			account = *input.Account
		}
		ref := accounts.Ref{Agent: input.Agent, ID: account}
		var outcome string
		err := s.withUsageAccount(ctx, ref, func() error {
			action, err := s.usageAction(s.ctx, ref, "manual", input.RequestID, time.Now().Add(7*24*time.Hour).UnixMilli())
			if err != nil {
				return err
			}
			if action.Agent != ref.Agent || action.Account != ref.ID || action.Kind != "manual" ||
				action.Attempts > 0 && action.Credit != derefText(input.CreditID) {
				return protocol.Reject("reset-credit-conflict", "同一次用卡不能更换账号或重置卡")
			}
			action.Request, action.Credit = input.RequestID, derefText(input.CreditID)
			outcome, err = s.spendUsageCredit(s.ctx, action)
			return err
		})
		return usageCreditOutcome{Outcome: outcome}, err
	}
	return s.usageAutomationState(ctx)
}

func (s *Server) withUsageAccount(ctx context.Context, ref accounts.Ref, run func() error) error {
	controller := &s.usageAutomation
	controller.stopMu.Lock()
	if s.ctx.Err() != nil {
		controller.stopMu.Unlock()
		return s.ctx.Err()
	}
	controller.active.Add(1)
	controller.stopMu.Unlock()
	defer controller.active.Done()
	value, _ := controller.locks.LoadOrStore(ref, make(chan struct{}, 1))
	lock := value.(chan struct{})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.ctx.Done():
		return s.ctx.Err()
	case lock <- struct{}{}:
		defer func() { <-lock }()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	return run()
}

func (s *Server) usageAutomationState(ctx context.Context) (usageAutomationState, error) {
	result := usageAutomationState{Policies: []usagePolicyView{}}
	policies, err := s.db.UsageAutomationPolicies(ctx)
	if err != nil {
		return result, err
	}
	for _, policy := range policies {
		account, found := s.usageAutomationAccount(accounts.Ref{Agent: policy.Agent, ID: policy.Account})
		enabled := found && policy.Identity != nil && sameText(account.Email, policy.Identity)
		if found && policy.Agent == "codex" {
			auth, signedIn := s.usageCreditCredentials(accounts.Ref{Agent: policy.Agent, ID: policy.Account})
			enabled = signedIn && codexPolicyMatches(policy, auth)
		}
		result.Policies = append(result.Policies, usagePolicyView{policy.UsageAutomationPolicy, !enabled})
	}
	result.Recent, err = s.db.RecentUsageAutomation(ctx)
	return result, err
}

func (s *Server) usageAutomationAccount(ref accounts.Ref) (accounts.AccountView, bool) {
	s.accounts.mu.Lock()
	defer s.accounts.mu.Unlock()
	account, found := s.loadAccountsLocked().Find(ref)
	return accounts.AccountView{Account: account, SignedIn: s.accounts.signedIn[ref]}, found
}

func (s *Server) usageAction(ctx context.Context, ref accounts.Ref, kind, id string, until int64) (store.UsageAutomationAction, error) {
	action, err := s.db.UsageAutomationAction(ctx, id)
	if !errors.Is(err, sql.ErrNoRows) {
		return action, err
	}
	account, found := s.usageAutomationAccount(ref)
	if !found {
		return action, protocol.Reject("account-not-found", "没有这个账号")
	}
	identity := account.Email
	var accountID string
	if ref.Agent == "codex" {
		auth, _ := s.usageCreditCredentials(ref)
		identity, accountID = auth.email(), auth.AccountID
	}
	return store.UsageAutomationAction{
		UsageAutomationEntry: store.UsageAutomationEntry{ID: id, Agent: ref.Agent, Account: ref.ID,
			Kind: kind, At: time.Now().UnixMilli(), State: "pending"},
		Identity: identity, Request: uuid.NewString(), Until: until, AccountID: accountID,
	}, nil
}

func (s *Server) usageCreditCredentials(ref accounts.Ref) (codexUsageCredentials, bool) {
	home := s.accountHomes().Path(ref.Agent, ref.ID)
	if home == "" {
		home = s.accountHomes().Config(ref.Agent)
	} else if s.accountHomes().Check(home, false) != nil {
		return codexUsageCredentials{}, false
	}
	return codexUsageToken(home)
}

// Called under the account's automation lock. SQLite records the request before the network call.
func (s *Server) spendUsageCredit(ctx context.Context, action store.UsageAutomationAction) (string, error) {
	ref := accounts.Ref{Agent: action.Agent, ID: action.Account}
	account, found := s.usageAutomationAccount(ref)
	if !found || ref.Agent != "codex" {
		return "", protocol.Reject("account-not-found", "没有可用的 Codex 账号")
	}
	auth, signedIn := s.usageCreditCredentials(ref)
	if !signedIn {
		return "", protocol.Reject("account-signed-out", "Codex 没有登录")
	}
	if !sameText(auth.email(), action.Identity) || action.AccountID != "" && action.AccountID != auth.AccountID {
		return "", protocol.Reject("reset-credit-identity-changed", "账号身份已改变，未使用重置卡")
	}
	actions, err := s.db.AccountUsageActions(ctx, ref.Agent, ref.ID)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(actions, func(entry store.UsageAutomationAction) bool {
		return entry.Kind != "warmup" && entry.ID != action.ID && entry.State == "pending" && entry.Attempts > 0
	}) {
		return "", protocol.Reject("reset-credit-unconfirmed", "上次用卡结果尚未确认，请先重试上次操作")
	}
	if action.State == "completed" {
		return "already-used", nil
	}
	action.State, action.At = "pending", time.Now().UnixMilli()
	action.Attempts++
	action.Next = action.At + (10 * time.Minute).Milliseconds()
	if saved, err := s.db.SaveUsageAutomationAction(ctx, action); err != nil {
		return "", err
	} else if !saved {
		return "", protocol.Reject("reset-credit-conflict", "同一次用卡不能更换账号或重置卡")
	}
	outcome, consumeErr := consumeCodexCredit(ctx, s.agentUsage.transport, auth, action.Request, action.Credit)
	if consumeErr != nil {
		action.Detail = new(consumeErr.Error())
	} else {
		action.Detail = &outcome
		action.State = "failed"
		if outcome == "reset" || outcome == "already-used" {
			action.State = "completed"
		}
	}
	settle, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, saveErr := s.db.SaveUsageAutomationAction(settle, action)
	if ctx.Err() == nil {
		s.refreshManagedAccountUsage(ctx, account.Account, true)
	}
	return outcome, errors.Join(consumeErr, saveErr)
}
