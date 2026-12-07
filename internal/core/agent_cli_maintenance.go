package core

import (
	"context"
	"encoding/json"
	"log"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"

	"helico/internal/daemon"
	"helico/internal/protocol"
)

type agentCLIStatus struct {
	Agent          string   `json:"agent"`
	Revision       uint64   `json:"revision"`
	CurrentVersion *string  `json:"currentVersion"`
	LatestVersion  *string  `json:"latestVersion"`
	Path           *string  `json:"path"`
	Channel        string   `json:"channel"`
	Availability   string   `json:"availability"`
	CanUpgrade     bool     `json:"canUpgrade"`
	Phase          string   `json:"phase"`
	Error          *string  `json:"error"`
	CheckedAt      *int64   `json:"checkedAt"`
	TerminalID     *string  `json:"terminalId"`
	Blockers       []string `json:"blockers"`
	UpgradeCommand *string  `json:"upgradeCommand"`
}

type agentCLIUpgrade struct {
	Status   agentCLIStatus     `json:"status"`
	Terminal *protocol.Terminal `json:"terminal"`
}

type agentCLIOperation struct {
	Status      agentCLIStatus  `json:"status"`
	ID          string          `json:"id"`
	Before      *string         `json:"before"`
	Target      *string         `json:"target"`
	Command     string          `json:"command"`
	SessionID   *string         `json:"sessionId"`
	Environment environmentView `json:"environment"`
	Cancelled   bool            `json:"cancelled,omitempty"`
}

func (op agentCLIOperation) active() bool {
	return op.Status.Phase == "starting" || op.Status.Phase == "running"
}

type agentCLIStart struct {
	agent     string
	done      chan struct{}
	cancelled bool
	result    agentCLIUpgrade
	err       error
}

type agentCLIMaintenance struct {
	mu        sync.Mutex
	reconcile sync.Mutex
	checks    singleflight.Group
	records   map[string]agentCLIOperation
	targets   map[string]cliTarget
	readers   map[string]int
	pending   *agentCLIStart
	client    *http.Client
	done      chan struct{}
}

func defaultCLIStatus(agent string) agentCLIStatus {
	return agentCLIStatus{Agent: agent, Channel: "unknown", Availability: "unknown", Phase: "idle", Blockers: []string{}}
}

func (m *agentCLIMaintenance) status(agent string) agentCLIStatus {
	if record, found := m.records[agent]; found {
		return record.Status
	}
	return defaultCLIStatus(agent)
}

func (s *Server) initAgentCLI() {
	m := &s.agentCLI
	m.records = make(map[string]agentCLIOperation)
	m.targets = make(map[string]cliTarget)
	m.readers = make(map[string]int)
	m.client = http.DefaultClient
	m.done = make(chan struct{})
	raw, err := s.db.AgentCLIOperations(s.ctx)
	if err != nil {
		log.Printf("Read CLI maintenance: %v", err)
	}
	for _, data := range raw {
		var op agentCLIOperation
		if json.Unmarshal(data, &op) == nil && uuid.Validate(op.ID) == nil && slices.Contains(agentKinds, op.Status.Agent) &&
			slices.Contains([]string{"idle", "checking", "starting", "running", "succeeded", "unchanged", "error", "cancelled"}, op.Status.Phase) {
			if op.Status.Blockers == nil {
				op.Status.Blockers = []string{}
			}
			m.records[op.Status.Agent] = op
		}
	}
}

func (s *Server) admitAgentCLI(agent string) (func(), error) {
	m := &s.agentCLI
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.records[agent].active() {
		return nil, protocol.Reject("agent-cli-maintenance-running", "agent-cli-maintenance-running")
	}
	if m.readers == nil {
		m.readers = make(map[string]int)
	}
	m.readers[agent]++
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.readers[agent]--; m.readers[agent] == 0 {
			delete(m.readers, agent)
		}
	}, nil
}

// Call with the maintenance mutex held. Save operations before publishing the new revision.
func (s *Server) saveAgentCLI(ctx context.Context, op agentCLIOperation, notify bool) (agentCLIStatus, error) {
	m := &s.agentCLI
	agent := op.Status.Agent
	op.Status.Revision = m.status(agent).Revision
	if notify {
		op.Status.Revision++
	}
	if op.ID != "" {
		if err := s.db.SaveAgentCLIOperation(ctx, agent, encodeJSON(op)); err != nil {
			return m.status(agent), err
		}
	}
	m.records[agent] = op
	if notify {
		s.broadcast("system.agentCliChanged", map[string]any{"status": op.Status})
	}
	return op.Status, nil
}

func (s *Server) agentCLICall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var input struct {
		Agent   string
		Refresh bool
	}
	if method == "system.agentCliStatus" {
		var issues taskParamIssues
		fields := issues.params(raw)
		if value := fields["agent"]; value != nil {
			input.Agent = issues.enum(value, []any{"agent"}, agentKinds)
		}
		if value := fields["refresh"]; value != nil {
			input.Refresh = isTrue(issues.boolean(value, []any{"refresh"}))
		}
		if err := issues.err(); err != nil {
			return nil, err
		}
	} else {
		fields, err := object(raw)
		if err != nil || json.Unmarshal(raw, &input) != nil || string(fields["refresh"]) == "null" || !slices.Contains(agentKinds, input.Agent) {
			return nil, invalid("invalid agent or refresh")
		}
	}
	switch method {
	case "system.upgradeAgentCli":
		return s.upgradeAgentCLI(ctx, input.Agent)
	case "system.cancelAgentCliUpgrade":
		return s.cancelAgentCLI(ctx, input.Agent)
	}
	s.reconcileAgentCLI(ctx)
	agents := agentKinds
	if input.Agent != "" {
		agents = []string{input.Agent}
	}
	environment := sync.OnceValues(func() (environmentView, error) {
		return s.checkEnvironment(ctx, input.Refresh)
	})
	results := make([]agentCLIStatus, len(agents))
	var checks sync.WaitGroup
	for index, agent := range agents {
		checks.Go(func() { results[index] = s.chechelicoCLI(ctx, agent, input.Refresh, environment) })
	}
	checks.Wait()
	return results, ctx.Err()
}

func (s *Server) chechelicoCLI(ctx context.Context, agent string, refresh bool, environment func() (environmentView, error)) agentCLIStatus {
	m := &s.agentCLI
	result, _, _ := m.checks.Do(agent, func() (any, error) {
		m.mu.Lock()
		status := m.status(agent)
		ttl := time.Hour
		if status.Error != nil || status.Availability == "unknown" {
			ttl = 5 * time.Minute
		}
		if m.records[agent].active() || m.pending != nil && m.pending.agent == agent ||
			!refresh && status.CheckedAt != nil && time.Since(time.UnixMilli(*status.CheckedAt)) < ttl {
			m.mu.Unlock()
			return status, nil
		}
		op := m.records[agent]
		op.Status = status
		op.Status.Phase, op.Status.Error, op.Status.Blockers = "checking", nil, []string{}
		_, _ = s.saveAgentCLI(ctx, op, true)
		m.mu.Unlock()

		view, err := environment()
		var target cliTarget
		if err == nil {
			status, target = s.cliStatusFromEnvironment(ctx, status, view)
		} else {
			status.CheckedAt, status.Phase, status.Error = new(time.Now().UnixMilli()), "error", new("agent-cli-command-failed")
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.records[agent].active() || ctx.Err() != nil {
			return m.status(agent), nil
		}
		m.targets[agent] = target
		op = m.records[agent]
		op.Status = status
		return s.saveAgentCLI(ctx, op, true)
	})
	return result.(agentCLIStatus)
}

func (s *Server) cliStatusFromEnvironment(ctx context.Context, status agentCLIStatus, environment environmentView) (agentCLIStatus, cliTarget) {
	agent := status.Agent
	status.CheckedAt, status.Phase, status.Error, status.Blockers = new(time.Now().UnixMilli()), "idle", nil, []string{}
	release, err := s.admitAgentCLI(agent)
	if err != nil {
		status.Phase, status.Error = "error", new("agent-cli-maintenance-running")
		return status, cliTarget{}
	}
	target := resolveCLITarget(ctx, s.home, agent, environment)
	release()
	if target.path == "" {
		missing := defaultCLIStatus(agent)
		missing.Availability, missing.CheckedAt = "missing", status.CheckedAt
		return missing, target
	}
	latest, err := cliLatestVersion(ctx, s.agentCLI.client, target)
	if err != nil {
		status.Error = new("agent-cli-network")
	}
	var reason string
	if target.update.Program != "" {
		_, reason = s.cliMaintenanceDaemon(ctx)
	}
	if status.Error == nil {
		status.Error = optionalText(reason)
	}
	status.Path, status.CurrentVersion, status.LatestVersion = &target.path, optionalText(target.version), optionalText(latest)
	status.Channel, status.UpgradeCommand = target.channel, optionalText(target.display)
	status.CanUpgrade = reason == "" && target.update.Program != "" && target.version != ""
	status.Availability = "unknown"
	if comparison, valid := compareCLIVersions(target.version, latest); valid && target.channel != "unknown" {
		status.Availability = "current"
		if comparison < 0 {
			status.Availability = "available"
		}
	} else if target.channel == "native" || target.channel == "desktop" {
		status.Availability = "managed"
	}
	status.CheckedAt = new(time.Now().UnixMilli())
	return status, target
}

func (s *Server) cliMaintenanceDaemon(ctx context.Context) (*daemon.Client, string) {
	conn, err := s.sessionDaemon(ctx)
	if err != nil {
		return nil, "daemon-unavailable"
	}
	var info struct{ Features []string }
	if err := conn.Call(ctx, "info", nil, &info); err != nil {
		return nil, "daemon-unavailable"
	}
	if !slices.Contains(info.Features, "agent-cli-maintenance") {
		return nil, "agent-cli-daemon-outdated"
	}
	return conn, ""
}

func (s *Server) upgradeAgentCLI(ctx context.Context, agent string) (agentCLIUpgrade, error) {
	m := &s.agentCLI
	m.mu.Lock()
	if pending := m.pending; pending != nil {
		status := m.status(agent)
		m.mu.Unlock()
		if pending.agent != agent {
			status.Error = new("agent-cli-maintenance-running")
			return agentCLIUpgrade{Status: status}, nil
		}
		select {
		case <-ctx.Done():
			return agentCLIUpgrade{}, ctx.Err()
		case <-pending.done:
			return pending.result, pending.err
		}
	}
	if op := m.records[agent]; op.active() {
		m.mu.Unlock()
		return agentCLIUpgrade{Status: op.Status, Terminal: s.cliUpgradeTerminal(ctx, op)}, nil
	}
	for _, op := range m.records {
		if op.active() {
			status := m.status(agent)
			status.Error = new("agent-cli-maintenance-running")
			m.mu.Unlock()
			return agentCLIUpgrade{Status: status}, nil
		}
	}
	starting := &agentCLIStart{agent: agent, done: make(chan struct{})}
	m.pending = starting
	m.mu.Unlock()

	starting.result, starting.err = s.startAgentCLIUpgrade(s.ctx, starting)
	m.mu.Lock()
	m.pending = nil
	close(starting.done)
	m.mu.Unlock()
	return starting.result, starting.err
}

func (s *Server) startAgentCLIUpgrade(ctx context.Context, starting *agentCLIStart) (agentCLIUpgrade, error) {
	m := &s.agentCLI
	agent := starting.agent
	failure := func(reason string) (agentCLIUpgrade, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		op := m.records[agent]
		op.Status = m.status(agent)
		op.Status.Phase, op.Status.Error = "error", &reason
		if reason == "agent-cli-cancelled" {
			op.Status.Phase = "cancelled"
		}
		status, err := s.saveAgentCLI(ctx, op, true)
		return agentCLIUpgrade{Status: status}, err
	}
	// A status call may already be validating this executable.
	_, _, _ = m.checks.Do(agent, func() (any, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.status(agent), nil
	})
	conn, reason := s.cliMaintenanceDaemon(ctx)
	if reason != "" {
		return failure(reason)
	}
	environment, err := s.checkEnvironment(ctx, true)
	if err != nil {
		return failure("agent-cli-command-failed")
	}
	m.mu.Lock()
	if starting.cancelled || m.readers[agent] != 0 {
		reason := "agent-cli-active"
		if starting.cancelled {
			reason = "agent-cli-cancelled"
		}
		m.mu.Unlock()
		return failure(reason)
	}
	status := m.status(agent)
	status.Phase, status.TerminalID, status.Error, status.Blockers = "starting", nil, nil, []string{}
	op := agentCLIOperation{ID: uuid.NewString(), Status: status, Environment: environment}
	_, err = s.saveAgentCLI(ctx, op, true)
	checked := m.targets[agent]
	m.mu.Unlock()
	if err != nil {
		return agentCLIUpgrade{}, err
	}
	target := resolveCLITarget(ctx, s.home, agent, environment)
	if checked.path == target.path && checked.canonical == target.canonical && checked.update.Program != "" &&
		(target.channel == "unknown" || target.version == "") && ctx.Err() == nil {
		// A CLI or package manager probe can time out while the executable remains unchanged.
		target = resolveCLITarget(ctx, s.home, agent, environment)
	}
	if checked.path != "" && !sameCLITarget(checked, target) {
		log.Printf("CLI upgrade target changed for %s (%s → %s)", agent, checked.channel, target.channel)
		return failure("agent-cli-target-changed")
	}
	if target.update.Program == "" || target.version == "" {
		return failure("agent-cli-source-unknown")
	}
	latest, err := cliLatestVersion(ctx, m.client, target)
	if err != nil {
		return failure("agent-cli-network")
	}
	m.mu.Lock()
	op.Status.CurrentVersion, op.Status.LatestVersion, op.Status.Path = &target.version, optionalText(latest), &target.path
	op.Status.Channel, op.Status.UpgradeCommand, op.Status.CanUpgrade = target.channel, optionalText(target.display), true
	op.Before, op.Target, op.Command = &target.version, optionalText(latest), target.display
	if starting.cancelled {
		m.mu.Unlock()
		return failure("agent-cli-cancelled")
	}
	if comparison, valid := compareCLIVersions(target.version, latest); valid && comparison >= 0 {
		op.Status.Phase, op.Status.Availability, op.Status.Error = "unchanged", "current", new("agent-cli-version-unchanged")
	}
	_, err = s.saveAgentCLI(ctx, op, true)
	m.targets[agent] = target
	m.mu.Unlock()
	if err != nil {
		return agentCLIUpgrade{}, err
	}
	if op.Status.Phase == "unchanged" {
		m.mu.Lock()
		status := m.status(agent)
		m.mu.Unlock()
		return agentCLIUpgrade{Status: status}, nil
	}
	blockers, err := s.releaseAgentCLIIdleChats(ctx, conn, agent)
	if err != nil {
		return failure("daemon-unavailable")
	}
	m.mu.Lock()
	if starting.cancelled {
		m.mu.Unlock()
		return failure("agent-cli-cancelled")
	}
	if len(blockers) != 0 {
		op.Status.Blockers = blockers
		op.Status.Phase, op.Status.Error = "error", new("agent-cli-active")
		status, err := s.saveAgentCLI(ctx, op, true)
		m.mu.Unlock()
		return agentCLIUpgrade{Status: status}, err
	}
	m.mu.Unlock()
	env := map[string]string{"HELICO_OWNER": "terminal:" + op.ID, "COLORTERM": "truecolor", "TERM_PROGRAM": "helico",
		"PATH": strings.Join(environment.SearchPath, string(os.PathListSeparator))}
	maps.Copy(env, target.update.Env)
	args := append([]string{}, target.update.Args...)
	launch := daemon.Launch{Agent: agent, UpgradeID: op.ID, Command: target.update.Program, Args: args, Env: env, Cwd: s.home, Cols: 120, Rows: 32}
	var spawned struct{ SessionID string }
	if err := conn.Call(ctx, "spawnCliUpgrade", launch, &spawned); err != nil {
		select {
		case <-conn.Done():
			m.mu.Lock()
			current := m.records[agent]
			current.Status.Error = new("daemon-unavailable")
			status, saveErr := s.saveAgentCLI(ctx, current, true)
			m.mu.Unlock()
			return agentCLIUpgrade{Status: status}, saveErr
		default:
			if strings.HasPrefix(err.Error(), "agent-cli-") {
				return failure(err.Error())
			}
			return failure("agent-cli-command-failed")
		}
	}
	m.mu.Lock()
	op = m.records[agent]
	op.SessionID = &spawned.SessionID
	op.Cancelled = op.Cancelled || starting.cancelled
	_, err = s.saveAgentCLI(ctx, op, false)
	m.mu.Unlock()
	if err != nil {
		return agentCLIUpgrade{}, err
	}
	return s.adoptAgentCLIUpgrade(ctx, conn, op)
}

func (s *Server) releaseAgentCLIIdleChats(ctx context.Context, conn *daemon.Client, agent string) ([]string, error) {
	var list struct{ Sessions []daemon.SessionInfo }
	if err := conn.Call(ctx, "list", nil, &list); err != nil {
		return nil, err
	}
	var blockers []string
	for _, live := range list.Sessions {
		if !live.Exited && (live.Agent == agent || live.Agent == "" && live.IO == "pipe") {
			blockers = append(blockers, live.SessionID)
		}
	}
	if len(blockers) == 0 {
		return blockers, nil
	}
	// The daemon can still own conversations after Core restarts or the desktop switches backends.
	if err := s.recoverChats(ctx, conn); err != nil {
		log.Printf("Restore conversations before upgrading %s: %v", agent, err)
		return blockers, nil
	}
	return slices.DeleteFunc(blockers, func(id string) bool {
		if value, found := s.chatSessions.Load(id); found && ctx.Err() == nil {
			stage := value.(*chatSession)
			return stage.chat.agent == agent && s.releaseIdleChat(ctx, conn, stage, 0)
		}
		return false
	}), nil
}

func sameCLITarget(a, b cliTarget) bool {
	return a.path == b.path && a.canonical == b.canonical && a.channel == b.channel && reflect.DeepEqual(a.update, b.update)
}

func (s *Server) cliUpgradeTerminal(ctx context.Context, op agentCLIOperation) *protocol.Terminal {
	terminals, err := s.db.Terminals(ctx)
	if err == nil {
		for _, terminal := range terminals {
			if terminal.ID == op.ID {
				return &terminal
			}
		}
	}
	return nil
}

func (s *Server) adoptAgentCLIUpgrade(ctx context.Context, conn *daemon.Client, op agentCLIOperation) (agentCLIUpgrade, error) {
	id := derefText(op.SessionID)
	if op.Cancelled {
		_ = conn.Call(ctx, "kill", map[string]string{"sessionId": id}, nil)
	}
	terminal := s.cliUpgradeTerminal(ctx, op)
	if terminal == nil && op.Status.TerminalID == nil {
		terminal = &protocol.Terminal{ID: op.ID, SessionID: id, Title: "升级 " + discussingAgentLabel(op.Status.Agent) + " CLI",
			Cwd: s.home, CreatedAt: time.Now().UnixMilli(), Command: &op.Command}
		if err := s.db.CreateTerminal(ctx, *terminal); err != nil {
			return agentCLIUpgrade{}, err
		}
		s.sendTerminalList(ctx)
	}
	var snapshot daemon.Snapshot
	if conn.Call(ctx, "attach", map[string]string{"sessionId": id}, &snapshot) == nil && snapshot.Exited {
		s.terminalExited(conn, id, snapshot.ExitCode)
		if terminal != nil {
			terminal.Exited, terminal.ExitCode = true, snapshot.ExitCode
		}
	}
	m := &s.agentCLI
	m.mu.Lock()
	defer m.mu.Unlock()
	current := m.records[op.Status.Agent]
	if current.Status.TerminalID == nil || current.Status.Error != nil {
		current.SessionID, current.Status.TerminalID = op.SessionID, &op.ID
		current.Status.Phase, current.Status.Error = "running", nil
		status, err := s.saveAgentCLI(ctx, current, true)
		return agentCLIUpgrade{Status: status, Terminal: terminal}, err
	}
	return agentCLIUpgrade{Status: current.Status, Terminal: terminal}, nil
}

func (s *Server) cancelAgentCLI(ctx context.Context, agent string) (agentCLIStatus, error) {
	m := &s.agentCLI
	m.mu.Lock()
	if start := m.pending; start != nil && start.agent == agent {
		start.cancelled = true
	}
	op := m.records[agent]
	if op.active() {
		op.Cancelled = true
		if _, err := s.saveAgentCLI(ctx, op, false); err != nil {
			status := m.status(agent)
			m.mu.Unlock()
			return status, err
		}
	}
	m.mu.Unlock()
	if op.active() && op.SessionID != nil {
		conn, reason := s.cliMaintenanceDaemon(ctx)
		if reason != "" {
			return op.Status, protocol.Reject(reason, reason)
		}
		if err := conn.Call(ctx, "kill", map[string]string{"sessionId": *op.SessionID}, nil); err != nil && err.Error() != "session-not-found" {
			return op.Status, err
		}
	}
	s.reconcileAgentCLI(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status(agent), nil
}

func (s *Server) watchAgentCLI() {
	defer close(s.agentCLI.done)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		s.reconcileAgentCLI(s.ctx)
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) reconcileAgentCLI(ctx context.Context) {
	m := &s.agentCLI
	m.reconcile.Lock()
	defer m.reconcile.Unlock()
	m.mu.Lock()
	var operations []agentCLIOperation
	for agent, op := range m.records {
		if op.active() && (m.pending == nil || m.pending.agent != agent) {
			operations = append(operations, op)
		}
	}
	m.mu.Unlock()
	if len(operations) == 0 {
		return
	}
	conn, reason := s.cliMaintenanceDaemon(ctx)
	if reason != "" {
		return
	}
	var list struct{ Sessions []daemon.SessionInfo }
	if conn.Call(ctx, "list", nil, &list) != nil {
		return
	}
	for _, op := range operations {
		index := slices.IndexFunc(list.Sessions, func(session daemon.SessionInfo) bool {
			return session.UpgradeID == op.ID && session.Agent == op.Status.Agent
		})
		if index == -1 {
			_ = s.finishAgentCLI(ctx, op, daemon.SessionInfo{})
			continue
		}
		session := list.Sessions[index]
		op.SessionID = &session.SessionID
		adopted, err := s.adoptAgentCLIUpgrade(ctx, conn, op)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("Recover CLI upgrade %s: %v", op.ID, err)
			}
			continue
		}
		if session.Exited {
			if s.finishAgentCLI(ctx, op, session) == nil && adopted.Terminal == nil {
				_ = conn.Call(ctx, "release", map[string]string{"sessionId": session.SessionID}, nil)
			}
		}
	}
}

func (s *Server) finishAgentCLI(ctx context.Context, op agentCLIOperation, session daemon.SessionInfo) error {
	agent := op.Status.Agent
	after := cliTarget{}
	if session.SessionID != "" {
		after = resolveCLITarget(ctx, s.home, agent, op.Environment)
	}
	comparison, comparable := compareCLIVersions(after.version, derefText(op.Before))
	reached, targetKnown := compareCLIVersions(after.version, derefText(op.Target))
	phase, reason := "error", ""
	switch {
	case session.SessionID == "":
		reason = "agent-cli-interrupted"
	case session.StopReason == "cancelled":
		phase, reason = "cancelled", "agent-cli-cancelled"
	case session.StopReason == "timed-out":
		reason = "agent-cli-timed-out"
	case session.ExitCode == nil || *session.ExitCode != 0:
		reason = "agent-cli-command-failed"
	case !comparable:
		reason = "agent-cli-version-unverified"
	case comparison > 0 && (op.Target == nil || targetKnown && reached >= 0):
		phase = "succeeded"
	case comparison == 0:
		phase, reason = "unchanged", "agent-cli-version-unchanged"
	default:
		reason = "agent-cli-target-not-reached"
	}
	m := &s.agentCLI
	m.mu.Lock()
	current := m.records[agent]
	current.Status.Phase, current.Status.Error = phase, optionalText(reason)
	if session.SessionID != "" {
		current.Status.CurrentVersion = optionalText(after.version)
	}
	current.Status.CheckedAt = new(time.Now().UnixMilli())
	if phase == "succeeded" && op.Target != nil {
		current.Status.Availability = "current"
	}
	_, err := s.saveAgentCLI(ctx, current, true)
	m.mu.Unlock()
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("Save CLI upgrade result: %v", err)
		}
		return err
	}
	switch agent {
	case "claude":
		s.claudeCatalogMu.Lock()
		s.claudeCatalog = nil
		s.claudeCatalogMu.Unlock()
	case "codex":
		s.codexCatalogMu.Lock()
		s.codexCatalog = nil
		s.codexCatalogMu.Unlock()
	}
	_, _ = s.checkEnvironment(ctx, true)
	return nil
}

func (s *Server) ownsAgentCLIUpgrade(sessionID string) bool {
	m := &s.agentCLI
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, op := range m.records {
		if op.active() && derefText(op.SessionID) == sessionID {
			return true
		}
	}
	return false
}
