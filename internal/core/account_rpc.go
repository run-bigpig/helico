package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"helico/internal/agents/accounts"
	"helico/internal/protocol"
	"helico/internal/store"
)

var agentAccountID = regexp.MustCompile(accounts.IDPattern)

type accountInput struct {
	accounts.Ref
	Label      *string
	Key        *accountKey
	AutoSwitch *bool
}

type addedAccount struct {
	Account  accounts.AccountView `json:"account"`
	Terminal *protocol.Terminal   `json:"terminal,omitempty"`
}

func (s *Server) accountsCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "accounts.list" {
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
		for _, account := range s.knownAccounts() {
			s.refreshAccountIdentity(ctx, account.Account)
		}
		s.accounts.mu.Lock()
		defer s.accounts.mu.Unlock()
		return s.loadAccountsLocked().View(s.accounts.signedIn), nil
	}
	input, err := parseAccountInput(method, raw)
	if err != nil {
		return nil, err
	}
	if method == "accounts.setAutoSwitch" {
		s.accounts.mu.Lock()
		defer s.accounts.mu.Unlock()
		next := *s.loadAccountsLocked()
		next.AutoSwitch = *input.AutoSwitch
		if err := s.saveAccountsLocked(next); err != nil {
			return nil, err
		}
		return s.publishAccountsLocked(), nil
	}
	label := input.Agent
	if index := slices.IndexFunc(discoverableAgents, func(agent discoverableAgent) bool { return agent.id == input.Agent }); index >= 0 {
		label = discoverableAgents[index].name
	}
	if !accounts.Supports(input.Agent) {
		return nil, protocol.Reject("account-unsupported", label+" 不支持多账号")
	}
	if method == "accounts.add" {
		if input.Key == nil && input.Agent == "codebuddy" {
			return nil, protocol.Reject("account-key-required", label+" 的其他账号要用 API Key 添加")
		}
		if input.Key != nil && input.Agent != "codebuddy" {
			return nil, protocol.Reject("account-key-unsupported", label+" 不支持 API Key 账号")
		}
	}
	if input.Key != nil {
		if _, known := accounts.CodeBuddyEnvironment(input.Key.Edition); input.Agent != "codebuddy" || !known {
			return nil, protocol.Reject("account-key-unsupported", fmt.Sprintf("%s 没有这个版本：%s", label, input.Key.Edition))
		}
	}
	s.accounts.mu.Lock()
	defer s.accounts.mu.Unlock()
	file := s.loadAccountsLocked()
	if method == "accounts.add" {
		return s.addAccountLocked(ctx, file, input)
	}
	account, found := file.Find(input.Ref)
	if !found {
		return nil, protocol.Reject("account-unknown", "没有这个账号")
	}
	switch method {
	case "accounts.login":
		if home := s.accountHomes().Path(account.Agent, account.ID); home != "" {
			if account.Edition != nil {
				return nil, protocol.Reject("account-key-unsupported", "这个账号用 API Key 登录，请在设置 → 账号里更换 Key")
			}
			if err := s.accountHomes().Prepare(account.Agent, home); err != nil {
				return nil, err
			}
		}
		return s.signInAccount(ctx, account)
	case "accounts.remove":
		return terminalOK, s.removeAccountLocked(ctx, file, account)
	case "accounts.activate":
		if file.ActiveOf(account.Agent) == account.ID {
			return file.View(s.accounts.signedIn), nil
		}
		next := *file
		next.Active = maps.Clone(file.Active)
		next.Active[account.Agent] = account.ID
		if err := s.saveAccountsLocked(next); err != nil {
			return nil, err
		}
		return s.publishAccountsLocked(), nil
	case "accounts.rename":
		account.Label = input.Label
		next := *file
		next.Accounts = slices.Clone(file.Accounts)
		next.Upsert(account)
		if err := s.saveAccountsLocked(next); err != nil {
			return nil, err
		}
		s.publishAccountsLocked()
		return accounts.AccountView{Account: account, SignedIn: s.accounts.signedIn[input.Ref]}, nil
	case "accounts.setKey":
		if account.Edition == nil {
			return nil, protocol.Reject("account-key-unsupported", "这个账号在终端里登录，不用 API Key")
		}
		account.Edition = &input.Key.Edition
		next := *file
		next.Accounts = slices.Clone(file.Accounts)
		next.Upsert(account)
		if err := s.saveKeyedAccountLocked(next, account, input.Key); err != nil {
			return nil, err
		}
		s.accounts.signedIn[input.Ref] = true
		s.publishAccountsLocked()
		return accounts.AccountView{Account: account, SignedIn: true}, nil
	}
	return nil, invalid("unknown account operation")
}

func parseAccountInput(method string, raw json.RawMessage) (accountInput, error) {
	var input accountInput
	var issues taskParamIssues
	fields := issues.params(raw)
	if fields == nil {
		return input, issues.err()
	}
	if method == "accounts.setAutoSwitch" {
		input.AutoSwitch = issues.boolean(fields["autoSwitch"], []any{"autoSwitch"})
		return input, issues.err()
	}
	input.Agent = issues.enum(fields["agent"], []any{"agent"}, agentKinds)
	if method != "accounts.add" {
		input.ID = issues.format(fields["id"], []any{"id"}, agentAccountID, "regex")
	}
	if method == "accounts.add" || method == "accounts.rename" {
		if label := fields["label"]; string(label) != "null" {
			input.Label = optionalText(issues.accountText(label, []any{"label"}, 0, 60, true))
		}
	}
	if key := fields["key"]; method == "accounts.setKey" || method == "accounts.add" && len(key) > 0 {
		if fields := issues.object(key, []any{"key"}); fields != nil {
			input.Key = &accountKey{
				APIKey:  issues.accountText(fields["apiKey"], []any{"key", "apiKey"}, 1, 4000, true),
				Edition: issues.accountText(fields["edition"], []any{"key", "edition"}, 1, 40, false),
			}
			if strings.ContainsRune(input.Key.APIKey, 0) {
				issues = append(issues, taskParamIssue{Code: "custom", Path: []any{"key", "apiKey"}, Message: "Invalid input"})
			}
		}
	}
	return input, issues.err()
}

func (issues *taskParamIssues) accountText(raw json.RawMessage, path []any, minimum, maximum int, trim bool) string {
	if value := issues.text(raw, path, 0, 0, trim); value != nil {
		issues.checkLength(textLength(*value), minimum, maximum, "string", path)
		return *value
	}
	return ""
}

func (s *Server) addAccountLocked(ctx context.Context, file *accounts.File, input accountInput) (addedAccount, error) {
	random := make([]byte, 4)
	if _, err := rand.Read(random); err != nil {
		return addedAccount{}, err
	}
	account := accounts.Account{ID: hex.EncodeToString(random), Agent: input.Agent, Label: input.Label, CreatedAt: time.Now().UnixMilli()}
	if _, exists := file.Find(accounts.Ref{Agent: account.Agent, ID: account.ID}); exists {
		return addedAccount{}, protocol.Reject("account-exists", "随机账号标识已被使用，请重试")
	}
	home := s.accountHomes().Path(account.Agent, account.ID)
	if _, err := os.Lstat(home); !errors.Is(err, fs.ErrNotExist) {
		if err == nil {
			err = protocol.Reject("account-exists", "账号目录已存在，请重试")
		}
		return addedAccount{}, err
	}
	if err := s.accountHomes().Prepare(account.Agent, home); err != nil {
		return addedAccount{}, err
	}
	next := *file
	next.Accounts = slices.Clone(file.Accounts)
	if input.Key != nil {
		account.Edition = &input.Key.Edition
		next.Upsert(account)
		if err := s.saveKeyedAccountLocked(next, account, input.Key); err != nil {
			_ = os.RemoveAll(home)
			return addedAccount{}, err
		}
		// Clients see the account added before its sign-in state changes.
		s.publishAccountsLocked()
		s.accounts.signedIn[accounts.Ref{Agent: account.Agent, ID: account.ID}] = true
		s.publishAccountsLocked()
		return addedAccount{Account: accounts.AccountView{Account: account, SignedIn: true}}, nil
	}
	next.Upsert(account)
	if err := s.saveAccountsLocked(next); err != nil {
		_ = os.RemoveAll(home)
		return addedAccount{}, err
	}
	s.publishAccountsLocked()
	terminal, err := s.signInAccount(ctx, account)
	if err != nil {
		return addedAccount{}, err
	}
	return addedAccount{Account: accounts.AccountView{Account: account, SignedIn: false}, Terminal: &terminal}, nil
}

func (s *Server) saveKeyedAccountLocked(next accounts.File, account accounts.Account, key *accountKey) error {
	instance := account.Agent + "/" + account.ID
	prior, err := s.credentials.Get(accounts.CredentialProvider, instance)
	if err != nil {
		return err
	}
	record := store.CredentialRecord{Credential: store.Credential{Kind: "api-key", Payload: map[string]string{"apiKey": key.APIKey}}, UpdatedAt: time.Now().UnixMilli()}
	if err := s.credentials.Set(accounts.CredentialProvider, instance, &record); err != nil {
		return err
	}
	if err := s.saveAccountsLocked(next); err != nil {
		return errors.Join(err, s.credentials.Set(accounts.CredentialProvider, instance, prior))
	}
	return nil
}

func (s *Server) removeAccountLocked(ctx context.Context, file *accounts.File, account accounts.Account) error {
	if account.ID == "default" {
		return protocol.Reject("account-default", "本机账号不能删除")
	}
	ref := accounts.Ref{Agent: account.Agent, ID: account.ID}
	home := s.accountHomes().Path(account.Agent, account.ID)
	if err := s.accountHomes().Check(home, false); err != nil {
		return err
	}
	instance := account.Agent + "/" + account.ID
	var prior *store.CredentialRecord
	if account.Edition != nil {
		var err error
		prior, err = s.credentials.Get(accounts.CredentialProvider, instance)
		if err != nil {
			return err
		}
		if err := s.credentials.Set(accounts.CredentialProvider, instance, nil); err != nil {
			return err
		}
	} else if _, err := os.Stat(home); err == nil {
		if err := s.signOutAccount(ctx, ref, home); err != nil {
			return err
		}
	}
	next := *file
	next.Active = maps.Clone(file.Active)
	next.Accounts = slices.DeleteFunc(slices.Clone(file.Accounts), func(a accounts.Account) bool { return a.Agent == ref.Agent && a.ID == ref.ID })
	if next.Active[ref.Agent] == ref.ID {
		delete(next.Active, ref.Agent)
	}
	if err := s.saveAccountsLocked(next); err != nil {
		if prior != nil {
			err = errors.Join(err, s.credentials.Set(accounts.CredentialProvider, instance, prior))
		}
		return err
	}
	delete(s.accounts.signedIn, ref)
	delete(s.accounts.lastRead, ref)
	s.agentUsage.mu.Lock()
	delete(s.agentUsage.list, accountUsageKey(ref.Agent, ref.ID))
	s.agentUsage.mu.Unlock()
	s.publishAccountsLocked()
	return os.RemoveAll(home)
}
