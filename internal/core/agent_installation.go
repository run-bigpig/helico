package core

import (
	"context"
	"encoding/json"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/agents/antigravity"
	"helico/internal/agents/cli"
	"helico/internal/backend"
	"helico/internal/daemon"
	"helico/internal/protocol"
)

type agentCLIInstallation struct {
	Agent   string `json:"agent"`
	Shell   string `json:"shell"`
	Command string `json:"command"`
}

func antigravityInstallation(data string) (agentCLIInstallation, string) {
	program, err := backend.CompanionPath("helico-helper")
	if err != nil || !cli.Executable(program) || !antigravity.Supported() {
		return agentCLIInstallation{}, ""
	}
	installation := agentCLIInstallation{Agent: "antigravity", Shell: "bash"}
	quote := func(text string) string { return "'" + strings.ReplaceAll(text, "'", "'\\''") + "'" }
	installation.Command = quote(program) + " install-antigravity --home " + quote(data)
	if runtime.GOOS == "windows" {
		quote := func(text string) string { return "'" + strings.ReplaceAll(text, "'", "''") + "'" }
		installation.Shell = "powershell"
		installation.Command = "& " + quote(program) + " install-antigravity --home " + quote(data)
	}
	return installation, program
}

func (s *Server) installAgentCLI(ctx context.Context, raw json.RawMessage) (protocol.Terminal, error) {
	var input struct{ Agent string }
	if json.Unmarshal(raw, &input) != nil || !slices.Contains(agentKinds, input.Agent) {
		return protocol.Terminal{}, invalid("invalid agent")
	}
	s.agentInstallMu.Lock()
	defer s.agentInstallMu.Unlock()
	installation, program := antigravityInstallation(s.dataHome)
	if input.Agent != "antigravity" || program == "" || antigravity.Executable(s.dataHome) != "" {
		return protocol.Terminal{}, protocol.Reject("agent-cli-install-unavailable", "此智能体目前没有可用的安装操作，请重新检测")
	}
	terminals, err := s.listTerminals(ctx)
	if err != nil {
		return protocol.Terminal{}, err
	}
	for _, terminal := range terminals {
		if !terminal.Exited && terminal.ConversationID == nil && derefText(terminal.Command) == installation.Command {
			return terminal, nil
		}
	}
	conn, err := s.sessionDaemon(ctx)
	if err != nil {
		return protocol.Terminal{}, err
	}
	id := uuid.NewString()
	terminal := protocol.Terminal{
		ID: id, Cwd: s.home, Title: "安装 Antigravity CLI", Command: &installation.Command, CreatedAt: time.Now().UnixMilli(),
	}
	launch := daemon.Launch{Command: program, Args: []string{"install-antigravity", "--home", s.dataHome}, Cwd: s.home,
		Cols: 120, Rows: 32, Env: map[string]string{"HELICO_OWNER": "terminal:" + id}}
	return s.spawnTerminal(ctx, conn, launch, terminal)
}

func (s *Server) refreshFinishedAgentInstall(ctx context.Context, sessionID string) {
	installation, program := antigravityInstallation(s.dataHome)
	if program == "" {
		return
	}
	terminals, err := s.db.Terminals(ctx)
	if err == nil && slices.ContainsFunc(terminals, func(terminal protocol.Terminal) bool {
		return terminal.SessionID == sessionID && terminal.ConversationID == nil && derefText(terminal.Command) == installation.Command
	}) {
		go func() { _, _ = s.checkEnvironment(s.ctx, true) }()
	}
}
