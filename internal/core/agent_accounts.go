package core

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"helico/internal/agents/accounts"
	"helico/internal/agents/cli"
	"helico/internal/daemon"
	"helico/internal/privatejson"
	"helico/internal/process"
	"helico/internal/protocol"
)

type agentAccountState struct {
	mu            sync.Mutex
	file          *accounts.File
	signedIn      map[accounts.Ref]bool
	lastRead      map[accounts.Ref]time.Time
	loginSessions sync.Map
	loginMu       sync.Mutex
	loginUpdates  sync.WaitGroup
}

func (controller *agentAccountState) wait() {
	controller.loginMu.Lock()
	controller.loginMu.Unlock()
	controller.loginUpdates.Wait()
}

type accountKey struct{ APIKey, Edition string }

func (s *Server) loadAccountsLocked() *accounts.File {
	if s.accounts.file == nil {
		file, err := accounts.Load(s.dataHome)
		if err != nil {
			log.Printf("Read Agent accounts: %v", err)
		}
		s.accounts.file = &file
		s.accounts.signedIn = make(map[accounts.Ref]bool)
		s.accounts.lastRead = make(map[accounts.Ref]time.Time)
	}
	return s.accounts.file
}

func (s *Server) saveAccountsLocked(next accounts.File) error {
	if err := accounts.Save(s.dataHome, next); err != nil {
		return err
	}
	s.accounts.file = &next
	return nil
}

func (s *Server) publishAccountsLocked() accounts.View {
	view := s.loadAccountsLocked().View(s.accounts.signedIn)
	s.broadcast("accounts.changed", map[string]any{"accounts": view})
	s.wakeSchedules()
	return view
}

func (s *Server) accountExists(agent, id string) bool {
	s.accounts.mu.Lock()
	defer s.accounts.mu.Unlock()
	_, found := s.loadAccountsLocked().Find(accounts.Ref{Agent: agent, ID: id})
	return found
}

func (s *Server) effectiveAccount(agent string, selected *string) string {
	s.accounts.mu.Lock()
	defer s.accounts.mu.Unlock()
	return s.loadAccountsLocked().Effective(agent, selected)
}

func (s *Server) prepareAgentAccount(agent string, selected *string) (string, map[string]string, error) {
	if !accounts.Supports(agent) {
		return "", nil, nil
	}
	s.accounts.mu.Lock()
	defer s.accounts.mu.Unlock()
	file := s.loadAccountsLocked()
	id := file.Effective(agent, selected)
	if id == "default" {
		return id, nil, nil
	}
	account, _ := file.Find(accounts.Ref{Agent: agent, ID: id})
	home := s.accountHomes().Path(agent, id)
	if err := s.accountHomes().Prepare(agent, home); err != nil {
		return "", nil, err
	}
	env := accounts.Environment(agent, home)
	if account.Edition != nil {
		edition, allowed := accounts.CodeBuddyEnvironment(*account.Edition)
		credential, err := s.credentials.Get(accounts.CredentialProvider, agent+"/"+id)
		if err != nil {
			return "", nil, err
		}
		if agent != "codebuddy" || !allowed || credential == nil || credential.Payload["apiKey"] == "" {
			return "", nil, protocol.Reject("account-key-missing", "这个账号没有 API Key，请在设置 → 账号里重新填写")
		}
		env["CODEBUDDY_API_KEY"] = credential.Payload["apiKey"]
		env["CODEBUDDY_INTERNET_ENVIRONMENT"] = edition
	}
	return id, env, nil
}

func (s *Server) knownAccounts() []accounts.AccountView {
	s.accounts.mu.Lock()
	defer s.accounts.mu.Unlock()
	return s.loadAccountsLocked().View(s.accounts.signedIn).Accounts
}

func (s *Server) readAccountIdentity(ctx context.Context, account accounts.Account) (*bool, *string) {
	home := s.accountHomes().Path(account.Agent, account.ID)
	if home != "" && s.accountHomes().Check(home, false) != nil {
		return new(false), nil
	}
	switch account.Agent {
	case "codex":
		if home == "" {
			home = s.accountHomes().Config(account.Agent)
		}
		auth, signedIn := codexUsageToken(home)
		return &signedIn, auth.email()
	case "claude":
		_, signedIn := readClaudeUsageCredentialsAt(ctx, s.home, home)
		config := filepath.Join(home, ".claude.json")
		if home == "" {
			config = filepath.Join(s.home, ".claude.json")
			if os.Getenv("CLAUDE_CONFIG_DIR") != "" {
				config = filepath.Join(s.accountHomes().Config("claude"), ".claude.json")
			}
		}
		var metadata struct {
			OAuthAccount struct{ EmailAddress *string }
		}
		_ = json.Unmarshal(privatejson.Read(config), &metadata)
		if signedIn {
			return &signedIn, metadata.OAuthAccount.EmailAddress
		}
		program, _ := accountCLI("claude")
		if program != "" {
			release, err := s.admitAgentCLI("claude")
			if err != nil {
				return nil, metadata.OAuthAccount.EmailAddress
			}
			defer release()
			signIn := probeClaudeAuthWithEnv(ctx, program, s.home, accounts.Environment("claude", home))
			return signIn, metadata.OAuthAccount.EmailAddress
		}
		return &signedIn, metadata.OAuthAccount.EmailAddress
	case "codebuddy":
		if account.Edition != nil {
			credential, err := s.credentials.Get(accounts.CredentialProvider, account.Agent+"/"+account.ID)
			if err != nil {
				return nil, nil
			}
			return new(credential != nil && credential.Payload["apiKey"] != ""), nil
		}
		return new(codeBuddySignedIn(s.home)), nil
	}
	return nil, nil
}

func (s *Server) refreshAccountIdentity(ctx context.Context, account accounts.Account) {
	signedIn, email := s.readAccountIdentity(ctx, account)
	if ctx.Err() != nil {
		return
	}
	ref := accounts.Ref{Agent: account.Agent, ID: account.ID}
	s.accounts.mu.Lock()
	defer s.accounts.mu.Unlock()
	file := s.loadAccountsLocked()
	current, exists := file.Find(ref)
	if !exists {
		return
	}
	changed := false
	if signedIn != nil && s.accounts.signedIn[ref] != *signedIn {
		s.accounts.signedIn[ref] = *signedIn
		changed = true
	}
	if email != nil && !sameText(current.Email, email) {
		next := *file
		next.Accounts = slices.Clone(file.Accounts)
		current.Email = email
		next.Upsert(current)
		if err := s.saveAccountsLocked(next); err == nil {
			changed = true
		}
	}
	if changed {
		s.publishAccountsLocked()
	}
}

func accountCLI(agent string) (string, []string) {
	paths := filepath.SplitList(os.Getenv("PATH"))
	program := cli.Find(agent, paths)
	if agent == "codebuddy" {
		return codeBuddyCommand(program, paths)
	}
	return program, nil
}

func (s *Server) signInAccount(ctx context.Context, account accounts.Account) (protocol.Terminal, error) {
	release, err := s.admitAgentCLI(account.Agent)
	if err != nil {
		return protocol.Terminal{}, err
	}
	defer release()
	if account.Edition != nil {
		return protocol.Terminal{}, protocol.Reject("account-key-unsupported", "这个账号用 API Key 登录，请在设置 → 账号里更换 Key")
	}
	program, args := accountCLI(account.Agent)
	if program == "" {
		return protocol.Terminal{}, protocol.Reject("agent-unavailable", "找不到 "+account.Agent+" CLI")
	}
	cwd, label := s.home, account.Agent
	var login []string
	switch account.Agent {
	case "claude":
		login, label = []string{"auth", "login"}, "Claude Code"
	case "codex":
		login, label = []string{"login"}, "Codex"
	case "codebuddy":
		cwd, label = s.accountHomes().Path(account.Agent, ".sign-in"), "CodeBuddy Code"
		if err := s.accountHomes().Check(cwd, true); err != nil {
			return protocol.Terminal{}, err
		}
	}
	title := "登录 " + label
	if account.Label != nil {
		title += "（" + *account.Label + "）"
	}
	id := uuid.NewString()
	display := strings.Join(append([]string{account.Agent}, login...), " ")
	terminal := protocol.Terminal{ID: id, Cwd: cwd, Title: title, CreatedAt: time.Now().UnixMilli(), Command: &display}
	env := accounts.Environment(account.Agent, s.accountHomes().Path(account.Agent, account.ID))
	if env == nil {
		env = make(map[string]string)
	}
	env["HELICO_OWNER"] = "terminal:" + id
	conn, err := s.sessionDaemon(ctx)
	if err != nil {
		return protocol.Terminal{}, err
	}
	terminal, err = s.spawnTerminal(ctx, conn, daemon.Launch{Command: program, Args: append(args, login...), Cwd: cwd,
		Agent: account.Agent, Env: env, Cols: 120, Rows: 32}, terminal)
	if err == nil {
		s.accounts.loginSessions.Store(terminal.SessionID, account)
		if exited, _, _ := s.db.TerminalExit(ctx, terminal.SessionID); exited {
			s.refreshFinishedAccount(terminal.SessionID)
		}
	}
	return terminal, err
}

func (s *Server) refreshFinishedAccount(sessionID string) {
	if account, exists := s.accounts.loginSessions.LoadAndDelete(sessionID); exists {
		s.accounts.loginMu.Lock()
		defer s.accounts.loginMu.Unlock()
		if s.ctx.Err() != nil {
			return
		}
		s.accounts.loginUpdates.Go(func() {
			saved := account.(accounts.Account)
			s.refreshAccountIdentity(s.ctx, saved)
			s.refreshManagedAccountUsage(s.ctx, saved, true)
		})
	}
}

func (s *Server) signOutAccount(ctx context.Context, ref accounts.Ref, home string) error {
	program, args := accountCLI(ref.Agent)
	if program == "" {
		return nil
	}
	release, err := s.admitAgentCLI(ref.Agent)
	if err != nil {
		return err
	}
	defer release()
	if ref.Agent == "claude" {
		args = append(args, "auth")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, program, append(args, "logout")...)
	command.Dir = s.home
	for key, value := range accounts.Environment(ref.Agent, home) {
		command.Env = append(command.Environ(), key+"="+value)
	}
	command.WaitDelay = time.Second
	process.HideConsole(command)
	_ = command.Run()
	return nil
}

func codeBuddySignedIn(home string) bool {
	data := filepath.Join(home, ".local", "share")
	switch runtime.GOOS {
	case "darwin":
		data = filepath.Join(home, "Library", "Application Support")
	case "windows":
		data = filepath.Join(home, "AppData", "Local")
	}
	dir := filepath.Join(data, "CodeBuddyExtension", "Data", "Public", "auth")
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		name, found := strings.CutSuffix(entry.Name(), ".info")
		if found && name != "" && !strings.Contains(name, ".") {
			if _, err := os.Lstat(filepath.Join(dir, entry.Name()+".logged-out")); errors.Is(err, fs.ErrNotExist) {
				return true
			}
		}
	}
	return false
}
