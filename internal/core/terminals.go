package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/backend"
	"helico/internal/daemon"
	"helico/internal/protocol"
)

var terminalOK = struct {
	OK bool `json:"ok"`
}{true}

func (s *Server) sessionDaemon(ctx context.Context) (*daemon.Client, error) {
	s.daemonMu.Lock()
	defer s.daemonMu.Unlock()
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	if s.daemonClient != nil {
		select {
		case <-s.daemonClient.Done():
		default:
			return s.daemonClient, nil
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()

	dial := func() (*daemon.Client, error) {
		probe, stop := context.WithTimeout(ctx, 300*time.Millisecond)
		defer stop()
		return daemon.Dial(probe, s.dataHome)
	}
	conn, err := dial()
	if err == nil {
		replace, err := retireLegacyDaemon(ctx, conn)
		if err != nil {
			conn.Close()
			return nil, err
		}
		if replace {
			conn.Close()
			conn = nil
		}
	}
	if conn == nil {
		if err := backend.StartCompanion(s.dataHome, "helico-daemon"); err != nil {
			return nil, err
		}
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for conn == nil {
			select {
			case <-ctx.Done():
				return nil, fmt.Errorf("daemon startup: %w (see daemon.log)", ctx.Err())
			case <-ticker.C:
				conn, _ = dial()
			}
		}
	}
	var info struct{ Features []string }
	if err := conn.Call(ctx, "info", nil, &info); err != nil {
		conn.Close()
		return nil, err
	}
	if !slices.Contains(info.Features, "helico-go-daemon") {
		conn.Close()
		return nil, errors.New("an existing daemon owns this data directory")
	}
	s.daemonClient = conn
	s.daemonReaders.Go(func() { s.readDaemonEvents(conn) })
	return conn, nil
}

func retireLegacyDaemon(ctx context.Context, conn *daemon.Client) (bool, error) {
	var info struct{ Features []string }
	if err := conn.Call(ctx, "info", nil, &info); err != nil {
		return false, err
	}
	if slices.Contains(info.Features, "helico-go-daemon") {
		return false, nil
	}
	var retirement struct {
		Retired bool
		Live    int
	}
	if err := conn.Call(ctx, "retire", nil, &retirement); err != nil {
		return false, fmt.Errorf("retire helico daemon: %w", err)
	}
	if !retirement.Retired {
		return false, protocol.Reject("legacy-daemon-busy", fmt.Sprintf("The previous daemon still owns %d active sessions. Close those sessions before restarting the daemon", retirement.Live))
	}
	select {
	case <-conn.Done():
		return true, nil
	case <-ctx.Done():
		return false, fmt.Errorf("wait for helico daemon to retire: %w", ctx.Err())
	}
}

func (s *Server) readDaemonEvents(conn *daemon.Client) {
	stop := context.AfterFunc(s.ctx, conn.Close)
	defer stop()
	defer s.wakeAwake()
	for event := range conn.Events() {
		if s.ctx.Err() != nil {
			return
		}
		if s.agentEvent(conn, event) {
			continue
		}
		switch event.Event {
		case "data":
			s.sendSessionEvent(event.SessionID, "sessions.data", map[string]any{
				"sessionId": event.SessionID, "data": event.Data, "offset": event.Offset,
			})
		case "exit":
			s.sendSessionEvent(event.SessionID, "sessions.exit", map[string]any{
				"sessionId": event.SessionID, "exitCode": event.ExitCode,
			})
			s.terminalExited(conn, event.SessionID, event.ExitCode)
		}
	}
}

func (s *Server) sendSessionEvent(id, method string, params any) {
	frame := protocol.Notification{JSONRPC: "2.0", Method: method, Params: params}
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()
	for c := range s.clients {
		if _, attached := c.attached.Load(id); attached {
			c.send(frame)
		}
	}
}

func (s *Server) terminalExited(conn *daemon.Client, sessionID string, code *int) {
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	changed, release, err := s.db.FinishTerminal(ctx, sessionID, code)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("record terminal exit: %v", err)
		}
		return
	}
	if release {
		_ = conn.Call(ctx, "release", map[string]string{"sessionId": sessionID}, nil)
	}
	if changed {
		s.sendTerminalList(ctx)
		s.refreshFinishedAgentInstall(ctx, sessionID)
		s.refreshFinishedAccount(sessionID)
	}
}

func (s *Server) sendTerminalList(ctx context.Context) {
	terminals, err := s.db.Terminals(ctx)
	if err == nil {
		s.broadcast("terminals.changed", map[string]any{"terminals": terminals})
	}
}

func userShell() (string, []string) {
	if runtime.GOOS == "windows" {
		pwsh, err := exec.LookPath("pwsh.exe")
		if err == nil && !strings.Contains(strings.ToLower(filepath.ToSlash(pwsh)), "/windowsapps/") {
			return pwsh, []string{"-NoLogo"}
		}
		return "powershell.exe", []string{"-NoLogo"}
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	return shell, []string{"-l"}
}

func (s *Server) openTerminal(ctx context.Context, cwd string, colorPrompt bool) (protocol.Terminal, error) {
	folder := s.home
	if filepath.IsAbs(cwd) {
		if info, err := os.Stat(cwd); err == nil && info.IsDir() {
			folder = cwd
		}
	}
	id := uuid.NewString()
	command, args := userShell()
	env := map[string]string{"HELICO_OWNER": "terminal:" + id}
	if colorPrompt {
		if prompt, err := s.terminalPromptEnv(command); err == nil {
			maps.Copy(env, prompt)
		}
	}
	conn, err := s.sessionDaemon(ctx)
	if err != nil {
		return protocol.Terminal{}, err
	}
	terminal := protocol.Terminal{ID: id, Cwd: folder, Title: filepath.Base(folder), CreatedAt: time.Now().UnixMilli()}
	launch := daemon.Launch{
		Command: command, Args: args, Cwd: folder, Cols: 100, Rows: 30, Env: env,
	}
	return s.spawnTerminal(ctx, conn, launch, terminal)
}

func (s *Server) spawnTerminal(ctx context.Context, conn *daemon.Client, launch daemon.Launch, terminal protocol.Terminal) (protocol.Terminal, error) {
	env := map[string]string{"COLORTERM": "truecolor", "TERM_PROGRAM": "helico"}
	if _, configured := os.LookupEnv("CLICOLOR"); !configured {
		env["CLICOLOR"] = "1"
	}
	maps.Copy(env, launch.Env)
	launch.Env = env
	useWSLLaunchPath(&launch)
	var result struct{ SessionID string }
	err := conn.Call(ctx, "spawn", launch, &result)
	if err != nil {
		return protocol.Terminal{}, err
	}
	terminal.SessionID = result.SessionID
	session := map[string]string{"sessionId": terminal.SessionID}
	if err := s.db.CreateTerminal(ctx, terminal); err != nil {
		// A failed database write must not leave a shell that core can never attach to.
		cleanup, cancel := context.WithTimeout(s.ctx, 5*time.Second)
		defer cancel()
		_ = conn.Call(cleanup, "kill", session, nil)
		return protocol.Terminal{}, err
	}
	s.sendTerminalList(ctx)
	var snapshot daemon.Snapshot
	if err := conn.Call(ctx, "attach", session, &snapshot); err == nil && snapshot.Exited {
		s.terminalExited(conn, terminal.SessionID, snapshot.ExitCode)
		terminal.Exited, terminal.ExitCode = true, snapshot.ExitCode
	}
	return terminal, nil
}

func useWSLLaunchPath(launch *daemon.Launch) {
	if runtime.GOOS != "linux" || os.Getenv("WSL_DISTRO_NAME") == "" {
		return
	}
	if _, set := launch.Env["PATH"]; set {
		return
	}
	if path := os.Getenv("PATH"); path != "" {
		// The daemon can outlive the core that originally supplied its PATH.
		if launch.Env == nil {
			launch.Env = make(map[string]string)
		}
		launch.Env["PATH"] = path
	}
}

func (s *Server) listTerminals(ctx context.Context) ([]protocol.Terminal, error) {
	terminals, err := s.db.Terminals(ctx)
	if err != nil || len(terminals) == 0 {
		return terminals, err
	}
	conn, err := s.sessionDaemon(ctx)
	if err != nil {
		// Keep persisted entries when daemon ownership cannot be established.
		return terminals, nil
	}
	var live struct{ Sessions []daemon.SessionInfo }
	if err := conn.Call(ctx, "list", nil, &live); err != nil {
		return nil, err
	}
	byID := make(map[string]daemon.SessionInfo, len(live.Sessions))
	for _, entry := range live.Sessions {
		byID[entry.SessionID] = entry
	}
	for _, terminal := range terminals {
		if terminal.Exited {
			continue
		}
		session, exists := byID[terminal.SessionID]
		if !exists || session.Exited {
			s.terminalExited(conn, terminal.SessionID, session.ExitCode)
		}
	}
	return s.db.Terminals(ctx)
}

func (s *Server) closeTerminal(ctx context.Context, conn *daemon.Client, sessionID string) error {
	ref := map[string]any{"sessionId": sessionID}
	if err := conn.Call(ctx, "kill", ref, nil); err != nil && err.Error() != "session-not-found" {
		return err
	}
	poll := time.NewTicker(40 * time.Millisecond)
	defer poll.Stop()
	force := time.NewTimer(2 * time.Second)
	defer force.Stop()
	for {
		var snapshot daemon.Snapshot
		err := conn.Call(ctx, "attach", ref, &snapshot)
		if err != nil && err.Error() != "session-not-found" {
			return err
		}
		if err != nil || snapshot.Exited {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-poll.C:
		case <-force.C:
			ref["force"] = true
			if err := conn.Call(ctx, "kill", ref, nil); err != nil && err.Error() != "session-not-found" {
				return err
			}
		}
	}
	if err := s.db.RemoveTerminal(ctx, sessionID); err != nil {
		return err
	}
	if s.ownsAgentCLIUpgrade(sessionID) {
		s.reconcileAgentCLI(ctx)
	} else {
		_ = conn.Call(ctx, "release", ref, nil)
	}
	s.sendTerminalList(ctx)
	return nil
}

func (s *Server) terminalCall(ctx context.Context, c *client, method string, raw json.RawMessage) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	if method == "terminals.list" {
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
		return s.listTerminals(ctx)
	}
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	params, err := object(raw)
	if err != nil {
		return nil, invalid("expected an object")
	}
	switch method {
	case "terminals.open":
		var input struct {
			Cwd         string
			ColorPrompt bool
		}
		if err := json.Unmarshal(raw, &input); err != nil || string(params["cwd"]) == "null" || string(params["colorPrompt"]) == "null" {
			return nil, invalid("invalid terminal options")
		}
		return s.openTerminal(ctx, input.Cwd, input.ColorPrompt)
	case "terminals.close":
		var id string
		if json.Unmarshal(params["id"], &id) != nil || len(id) != 36 || uuid.Validate(id) != nil {
			return nil, invalid("id must be a UUID")
		}
		sessionID, err := s.db.TerminalSession(ctx, id)
		if err != nil || sessionID == "" {
			return terminalOK, err
		}
		conn, err := s.sessionDaemon(ctx)
		if err != nil {
			return nil, err
		}
		return terminalOK, s.closeTerminal(ctx, conn, sessionID)
	}

	var input struct {
		SessionID  string
		FromOffset *int64
		Data       *string
		Cols       int
		Rows       int
	}
	if json.Unmarshal(raw, &input) != nil || input.SessionID == "" {
		return nil, invalid("sessionId must be a nonempty string")
	}
	if method == "sessions.detach" {
		c.attached.Delete(input.SessionID)
		return terminalOK, nil
	}
	owns, err := s.db.OwnsTerminalSession(ctx, input.SessionID)
	if err != nil {
		return nil, err
	}
	if !owns {
		if method == "sessions.resize" {
			return terminalOK, nil
		}
		return nil, protocol.Reject("chat-session", "this session runs in chat mode")
	}

	conn, err := s.sessionDaemon(ctx)
	if err != nil {
		return nil, err
	}
	ref := map[string]any{"sessionId": input.SessionID}
	switch method {
	case "sessions.attach":
		if input.FromOffset != nil && *input.FromOffset < 0 {
			return nil, invalid("fromOffset must be nonnegative")
		}
		c.attached.Store(input.SessionID, true)
		var snapshot daemon.Snapshot
		if err := conn.Call(ctx, "attach", ref, &snapshot); err != nil || snapshot.IO == "pipe" {
			c.attached.Delete(input.SessionID)
			if err != nil {
				return nil, err
			}
			return nil, protocol.Reject("chat-session", "this session runs in chat mode")
		}
		snapshot = snapshot.ReplayFrom(input.FromOffset)
		result := map[string]any{
			"buffer": snapshot.Buffer, "bufferStart": snapshot.BufferStart, "endOffset": snapshot.EndOffset, "exited": snapshot.Exited,
		}
		if len(snapshot.Sizes) > 0 {
			result["sizes"] = snapshot.Sizes
		}
		return result, nil
	case "sessions.write":
		if input.Data == nil {
			return nil, invalid("data must be a string")
		}
		ref["data"] = *input.Data
	case "sessions.resize":
		if input.Cols <= 0 || input.Cols > 1000 || input.Rows <= 0 || input.Rows > 1000 {
			return nil, invalid("terminal dimensions must be between 1 and 1000")
		}
		ref["cols"], ref["rows"] = input.Cols, input.Rows
	}
	return terminalOK, conn.Call(ctx, strings.TrimPrefix(method, "sessions."), ref, nil)
}
