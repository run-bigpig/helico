package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"time"

	"helico/internal/agents/accounts"
	"helico/internal/agents/antigravity"
	"helico/internal/agents/claude"
	"helico/internal/agents/cli"
	"helico/internal/agents/codex"
	"helico/internal/agents/dsh"
	"helico/internal/agents/opencode"
	"helico/internal/agents/pi"
	"helico/internal/agents/zcode"
)

const environmentTTL = 5 * time.Minute

type environmentCheck struct {
	Tool     string       `json:"tool"`
	Status   string       `json:"status"`
	Version  *string      `json:"version"`
	Path     *string      `json:"path"`
	SignedIn *bool        `json:"signedIn"`
	AuthMode cli.AuthMode `json:"authMode,omitempty"`
	Problem  string       `json:"problem,omitempty"`
}

func (check *environmentCheck) setAuth(auth cli.AuthStatus) {
	check.SignedIn, check.AuthMode = auth.SignedIn, auth.Mode
}

type agentLocation struct {
	Source string `json:"source"`
	Path   string `json:"path"`
}

type detectedAgent struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Locations []agentLocation `json:"locations"`
	CLICheck  *cli.Check      `json:"cliCheck,omitempty"`
}

type environmentView struct {
	Checks           []environmentCheck     `json:"checks"`
	DetectedAgents   []detectedAgent        `json:"detectedAgents"`
	SearchPath       []string               `json:"searchPath"`
	CheckedAt        int64                  `json:"checkedAt"`
	CLIInstallations []agentCLIInstallation `json:"cliInstallations,omitempty"`
	EnabledAgents    []string               `json:"enabledAgents,omitzero"`
}

type discoverableAgent struct {
	id, name     string
	commands     []string
	applications map[string][]string
}

var discoverableAgents = []discoverableAgent{
	{id: "git", name: "Git", commands: []string{"git"}},
	{id: "claude", name: "Claude Code", commands: []string{"claude"}},
	{id: "codex", name: "Codex", commands: []string{"codex"}},
	{id: "cursor", name: "Cursor", applications: map[string][]string{
		"darwin": {"Cursor.app"}, "windows": {"cursor/Cursor.exe"}, "linux": {"cursor/cursor", "Cursor/cursor", "cursor", "Cursor.AppImage"},
	}},
	{id: "opencode", name: "OpenCode", applications: map[string][]string{"darwin": {"OpenCode.app"}}},
	{id: "pi", name: "Pi", commands: []string{"pi"}},
	{id: "dsh", name: "DeepSeek Harness", commands: []string{"dsh"}, applications: map[string][]string{"darwin": {"DeepSeek Harness.app", "DSH Desktop.app"}}},
	{id: "antigravity", name: "Antigravity", applications: map[string][]string{"darwin": {"Antigravity.app"}}},
	{id: "zcode", name: "ZCode", commands: []string{"zcode"}, applications: map[string][]string{"darwin": {"ZCode.app"}}},
	{id: "kimi", name: "Kimi Code", commands: []string{"kimi"}},
	{id: "gemini", name: "Gemini CLI", commands: []string{"gemini"}},
	{id: "codebuddy", name: "CodeBuddy", commands: []string{"codebuddy", "cbc"}},
	{id: "codearts", name: "CodeArts", commands: []string{"codearts"}},
	{id: "windsurf", name: "Windsurf", applications: map[string][]string{"darwin": {"Windsurf.app"}}},
	{id: "kiro", name: "Kiro", applications: map[string][]string{"darwin": {"Kiro.app"}}},
	{id: "aider", name: "Aider", commands: []string{"aider"}},
	{id: "copilot", name: "GitHub Copilot CLI", commands: []string{"copilot"}},
	{id: "goose", name: "Goose", commands: []string{"goose"}, applications: map[string][]string{"darwin": {"Goose.app"}}},
	{id: "amp", name: "Amp", commands: []string{"amp"}},
}

func (s *Server) environmentCall(ctx context.Context, params json.RawMessage) (environmentView, error) {
	var input struct{ Refresh bool }
	fields, err := object(params)
	if err != nil || json.Unmarshal(params, &input) != nil || string(fields["refresh"]) == "null" {
		return environmentView{}, invalid("refresh must be a boolean")
	}
	return s.checkEnvironment(ctx, input.Refresh)
}

func (s *Server) remoteEnvironment(ctx context.Context) (environmentView, error) {
	view, err := s.checkEnvironment(ctx, false)
	if err != nil {
		return environmentView{}, err
	}
	settings, _, err := loadChatSettings(filepath.Join(s.dataHome, "chat-settings.json"))
	if err != nil {
		return environmentView{}, err
	}
	view.EnabledAgents = []string{}
	for _, agent := range agentKinds {
		if !slices.Contains(settings.DisabledAgents, agent) && slices.ContainsFunc(view.Checks, func(check environmentCheck) bool {
			return check.Tool == agent && check.Status != "missing"
		}) {
			view.EnabledAgents = append(view.EnabledAgents, agent)
		}
	}
	view.SearchPath = []string{}
	view.CLIInstallations = nil
	view.Checks = slices.Clone(view.Checks)
	for index := range view.Checks {
		view.Checks[index].Path = nil
	}
	view.DetectedAgents = []detectedAgent{}
	return view, nil
}

func (s *Server) checkEnvironment(ctx context.Context, refresh bool) (environmentView, error) {
	s.environmentMu.Lock()
	defer s.environmentMu.Unlock()
	previous := s.environment
	if !refresh && previous != nil && time.Since(time.UnixMilli(previous.CheckedAt)) < environmentTTL {
		return *previous, nil
	}
	view := probeEnvironmentWithAccess(ctx, s.home, s.dataHome, filepath.SplitList(os.Getenv("PATH")), previous, s.admitAgentCLI)
	if err := ctx.Err(); err != nil {
		return environmentView{}, err
	}
	s.environment = &view
	if previous == nil || !reflect.DeepEqual(previous.Checks, view.Checks) ||
		!reflect.DeepEqual(previous.DetectedAgents, view.DetectedAgents) || !reflect.DeepEqual(previous.SearchPath, view.SearchPath) ||
		!reflect.DeepEqual(previous.CLIInstallations, view.CLIInstallations) {
		s.broadcast("system.environmentChanged", map[string]any{"environment": view})
	}
	return view, nil
}

func (s *Server) watchEnvironment() {
	ticker := time.NewTicker(environmentTTL)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			_, _ = s.checkEnvironment(s.ctx, true)
		}
	}
}

func probeEnvironment(ctx context.Context, home, dataHome string, paths []string) environmentView {
	return probeEnvironmentWithAccess(ctx, home, dataHome, paths, nil, nil)
}

func probeEnvironmentWithAccess(ctx context.Context, home, dataHome string, paths []string, previous *environmentView,
	admit func(string) (func(), error)) environmentView {
	view := environmentView{Checks: []environmentCheck{}, DetectedAgents: []detectedAgent{}, SearchPath: []string{}}
	for _, path := range paths {
		if path != "" {
			view.SearchPath = append(view.SearchPath, path)
		}
	}
	appDirectories := applicationDirectories(home)
	checks := make([]environmentCheck, len(discoverableAgents))
	detected := make([]detectedAgent, len(discoverableAgents))
	var probes sync.WaitGroup
	for index, agent := range discoverableAgents {
		probes.Go(func() {
			if admit != nil && slices.Contains(agentKinds, agent.id) {
				release, err := admit(agent.id)
				if err != nil {
					checks[index] = environmentCheck{Tool: agent.id, Status: "unknown"}
					if previous != nil {
						for _, check := range previous.Checks {
							if check.Tool == agent.id {
								checks[index] = check
								break
							}
						}
						for _, location := range previous.DetectedAgents {
							if location.ID == agent.id {
								detected[index] = location
								break
							}
						}
					}
					return
				}
				defer release()
			}
			checks[index], detected[index] = probeAgentEnvironment(ctx, agent, view.SearchPath, appDirectories, home, dataHome)
		})
	}
	probes.Wait()
	for index, check := range checks {
		if check.Tool == "git" || slices.Contains(agentKinds, check.Tool) {
			view.Checks = append(view.Checks, check)
		}
		if check.Tool != "git" && len(detected[index].Locations) > 0 {
			view.DetectedAgents = append(view.DetectedAgents, detected[index])
		}
		if check.Tool == "antigravity" && check.Status == "missing" {
			if installation, program := antigravityInstallation(dataHome); program != "" {
				view.CLIInstallations = []agentCLIInstallation{installation}
			}
		}
	}
	view.CheckedAt = time.Now().UnixMilli()
	return view
}

func probeAgentEnvironment(ctx context.Context, agent discoverableAgent, paths, appDirs []string, home, dataHome string) (environmentCheck, detectedAgent) {
	check := environmentCheck{Tool: agent.id, Status: "missing"}
	detected := detectedAgent{ID: agent.id, Name: agent.name}
	if agent.id == "codearts" {
		return probeCodeArtsEnvironment(ctx, paths, home, check, detected)
	}
	if agent.id == "gemini" {
		return probeGeminiEnvironment(ctx, paths, home, check, detected)
	}
	if agent.id == "kimi" {
		return probeKimiEnvironment(ctx, paths, home, check, detected)
	}
	if agent.id == "codebuddy" {
		return probeCodeBuddyEnvironment(ctx, paths, home, check, detected)
	}
	if agent.id == "opencode" {
		if launcher, program := opencode.Find(paths); program != "" {
			versionCheck := opencode.ProbeVersion(ctx, program)
			check.Path, check.Version, check.Status = &launcher, versionCheck.Version, "ok"
			if versionCheck.Version == nil {
				check.Status, check.Problem = "unknown", "probe-failed"
			} else if !opencode.Compatible(*versionCheck.Version) {
				check.Status, check.Problem = "unknown", "incompatible-version"
			} else {
				check.setAuth(opencode.ProbeAuth(ctx, program, home))
			}
			detected.CLICheck = &versionCheck
			detected.Locations = append(detected.Locations, agentLocation{Source: "cli", Path: launcher})
		}
	}
	if agent.id == "cursor" {
		check = probeCursorCLI(ctx, paths, home)
		if check.Path != nil {
			status := "unverified"
			if check.Version != nil {
				status = "responded"
			}
			detected.CLICheck = &cli.Check{Status: status, Version: check.Version, Reason: optionalText(check.Problem)}
			detected.Locations = append(detected.Locations, agentLocation{Source: "cli", Path: *check.Path})
		}
	}
	for _, command := range agent.commands {
		if path := cli.Find(command, paths); path != "" {
			detected.Locations = append(detected.Locations, agentLocation{Source: "cli", Path: path})
		}
	}
	if agent.id == "antigravity" {
		if path := antigravity.Executable(dataHome); path != "" {
			check.Path, check.Version, check.SignedIn, check.Status = &path, optionalText(antigravity.Version), antigravitySignedIn(home), "ok"
			detected.Locations = append(detected.Locations, agentLocation{Source: "cli", Path: path})
		}
	} else if check.Path == nil && len(detected.Locations) != 0 {
		path := detected.Locations[0].Path
		var versionCheck cli.Check
		var authCommand cliCommand
		switch agent.id {
		case "codex", "claude":
			authCommand = planMaintenanceCommand(path, paths)
			if authCommand.Program != "" {
				versionCheck, _ = cli.RunVersion(ctx, authCommand.Program, home, authCommand.Env, 5*time.Second, authCommand.Args...)
			} else {
				versionCheck, _ = cli.ProbeVersion(ctx, path)
			}
		case "dsh":
			versionCheck = resolveDSH(path, paths).version(ctx)
		case "zcode":
			versionCheck = cli.Check{Status: "unverified", Reason: optionalText("probe-failed")}
			if program, args := zcodeCommand(path, paths); program != "" {
				versionCheck, _ = cli.RunVersion(ctx, program, home, nil, 15*time.Second, args...)
			}
		case "pi":
			versionCheck = cli.Check{Status: "unverified", Reason: optionalText("probe-failed")}
			if program, args := piCLI(path, paths); program != "" {
				versionCheck = probePiVersion(ctx, program, home, args)
			}
		default:
			versionCheck, _ = cli.ProbeVersion(ctx, path)
		}
		detected.CLICheck = &versionCheck
		check.Path, check.Version, check.Status = &path, versionCheck.Version, "ok"
		if versionCheck.Version == nil {
			check.Status, check.Problem = "unknown", "probe-failed"
		} else if agent.id == "codex" && authCommand.Program != "" {
			configHome := (accounts.Homes{UserHome: home}).Config("codex")
			check.setAuth(codex.ProbeAuth(ctx, authCommand.Program, home, configHome, authCommand.Env, authCommand.Args...))
		} else if agent.id == "claude" && authCommand.Program != "" {
			check.setAuth(claude.ProbeAuth(ctx, authCommand.Program, home, authCommand.Env, authCommand.Args...))
		} else if agent.id == "dsh" && *versionCheck.Version != dshCompatibleVersion || agent.id == "pi" && !piCompatible(*versionCheck.Version) {
			check.Status, check.Problem = "unknown", "incompatible-version"
		} else {
			switch agent.id {
			case "dsh":
				check.setAuth(dsh.AuthStatus(home))
			case "pi":
				check.setAuth(pi.AuthStatus(home))
			case "zcode":
				check.setAuth(zcode.AuthStatus(home))
			}
		}
	}
	for _, name := range agent.applications[runtime.GOOS] {
		for _, directory := range appDirs {
			path := filepath.Join(directory, name)
			if runtime.GOOS == "darwin" {
				if info, err := os.Stat(filepath.Join(path, "Contents", "Info.plist")); err == nil && info.Mode().IsRegular() {
					detected.Locations = append(detected.Locations, agentLocation{Source: "application", Path: path})
				}
			} else if cli.Executable(path) {
				detected.Locations = append(detected.Locations, agentLocation{Source: "application", Path: path})
			}
		}
	}
	return check, detected
}

func probeClaudeAuth(ctx context.Context, path, home string) *bool {
	return probeClaudeAuthWithEnv(ctx, path, home, nil)
}

func probeClaudeAuthWithEnv(ctx context.Context, path, home string, env map[string]string) *bool {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil
	}
	auth := claude.ProbeAuth(ctx, absolute, home, env)
	if auth.Mode != "" {
		return new(true)
	}
	return auth.SignedIn
}

func applicationDirectories(home string) []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{"/Applications", filepath.Join(home, "Applications")}
	case "windows":
		var directories []string
		if appData := os.Getenv("LOCALAPPDATA"); appData != "" {
			directories = append(directories, filepath.Join(appData, "Programs"))
		}
		for _, variable := range []string{"ProgramFiles", "ProgramFiles(x86)"} {
			if directory := os.Getenv(variable); directory != "" {
				directories = append(directories, directory)
			}
		}
		return directories
	case "linux":
		return []string{"/usr/share", "/opt", "/usr/bin", "/usr/local/bin", filepath.Join(home, ".local", "share"), filepath.Join(home, ".local", "bin"), filepath.Join(home, "Applications")}
	default:
		return nil
	}
}
