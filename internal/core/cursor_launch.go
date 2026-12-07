package core

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"helico/internal/agents/acp"
	"helico/internal/agents/cli"
	"helico/internal/process"
	"helico/internal/protocol"
	"helico/internal/store"
)

var cursorModes = map[string]string{"ask": "agent", "plan": "plan", "readOnly": "ask"}
var cursorVersion = regexp.MustCompile(`^(\d{4}\.\d{2}\.\d{2})(?:-[\w.-]+)?`)
var cursorEscape = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
var cursorName = regexp.MustCompile(`(?i)Cursor (?:Agent|CLI)`)
var cursorACPHelp = regexp.MustCompile(`(?i)\bacp\b`)

func cursorExecutable(launcher string) (string, []string) {
	if runtime.GOOS != "windows" || strings.EqualFold(filepath.Ext(launcher), ".exe") {
		return launcher, nil
	}
	script := strings.TrimSuffix(launcher, filepath.Ext(launcher)) + ".ps1"
	powershell := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if !filepath.IsAbs(powershell) || !cli.Executable(powershell) || !cli.Executable(script) {
		return "", nil
	}
	// The vendor shim selects its installed revision and runs its own Node.
	return powershell, []string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script}
}

func cursorOutput(ctx context.Context, launcher, home string, args ...string) (string, error) {
	timeout := 10 * time.Second
	if runtime.GOOS == "windows" {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	program, prefix := cursorExecutable(launcher)
	command := exec.CommandContext(ctx, program, append(prefix, args...)...)
	command.Dir, command.WaitDelay = home, time.Second
	process.HideConsole(command)
	output := process.LimitedBuffer{Limit: 128 << 10}
	command.Stdout = &output
	err := command.Run()
	return strings.TrimSpace(cursorEscape.ReplaceAllString(output.String(), "")), err
}

func findCursorCLI(ctx context.Context, paths []string, home string) string {
	for _, name := range []string{"cursor-agent", "agent"} {
		for _, dir := range paths {
			if dir == "" {
				continue
			}
			dir, err := filepath.Abs(dir)
			if err != nil {
				continue
			}
			launcher := cli.Find(name, []string{dir})
			if launcher == "" {
				continue
			}
			if program, _ := cursorExecutable(launcher); program == "" {
				continue
			}
			if name == "cursor-agent" {
				return launcher
			}
			resolved, _ := filepath.EvalSymlinks(launcher)
			if strings.HasPrefix(strings.ToLower(filepath.Base(resolved)), "cursor-agent") {
				return launcher
			}
			if help, err := cursorOutput(ctx, launcher, home, "--help"); err == nil && cursorName.MatchString(help) {
				return launcher
			}
		}
	}
	return ""
}

func probeCursorCLI(ctx context.Context, paths []string, home string) environmentCheck {
	check := environmentCheck{Tool: "cursor", Status: "missing"}
	program := findCursorCLI(ctx, paths, home)
	if program == "" {
		return check
	}
	check.Path, check.Status, check.Problem = &program, "unknown", "probe-failed"
	if version, err := cursorOutput(ctx, program, home, "--version"); err == nil && version != "" {
		check.Version = &version
		check.Problem = "incompatible-version"
		if parsed := cursorVersion.FindStringSubmatch(version); len(parsed) > 0 && parsed[1] >= "2026.10.01" {
			if help, err := cursorOutput(ctx, program, home, "acp", "--help"); err == nil && cursorACPHelp.MatchString(help) {
				check.Status, check.Problem = "ok", ""
			}
		}
	}
	if check.Status == "ok" && strings.TrimSpace(os.Getenv("CURSOR_API_KEY")) != "" {
		check.AuthMode = cli.APIKey
		return check
	}
	if text, err := cursorOutput(ctx, program, home, "about", "--format", "json"); err == nil {
		start := strings.IndexByte(text, '{')
		var account map[string]json.RawMessage
		if start >= 0 && json.NewDecoder(strings.NewReader(text[start:])).Decode(&account) == nil {
			var email *string
			if raw := account["userEmail"]; raw != nil && json.Unmarshal(raw, &email) == nil {
				signedIn := derefText(email) != ""
				check.SignedIn = &signedIn
			}
		}
	}
	return check
}

func requireCursor(ctx context.Context, home string) (string, []string, error) {
	check := probeCursorCLI(ctx, filepath.SplitList(os.Getenv("PATH")), home)
	switch {
	case check.Path == nil:
		return "", nil, protocol.Reject("cursor-cli-missing", "未找到 Cursor CLI，请安装后重新检测")
	case check.Status != "ok":
		return "", nil, protocol.Reject("cursor-upgrade-required", "请升级 Cursor CLI，helico 需要支持 ACP 的版本")
	case check.SignedIn != nil && !*check.SignedIn:
		return "", nil, protocol.Reject("cursor-signed-out", "请在终端运行 agent login，登录 Cursor 后重试")
	}
	program, args := cursorExecutable(*check.Path)
	if program == "" {
		return "", nil, protocol.Reject("cursor-cli-missing", "无法启动 Cursor CLI，请检查安装目录")
	}
	return program, args, nil
}

func acpInitialize(agent string) map[string]any {
	params := acp.Initialize("1")
	if agent == "cursor" {
		params["clientCapabilities"].(map[string]any)["_meta"] = map[string]bool{"parameterizedModelPicker": true, "subagents": true}
	}
	return params
}

func (s *Server) readCursorCatalog(ctx context.Context) *chatCatalog {
	program, args, err := requireCursor(ctx, s.home)
	if err != nil {
		return nil
	}
	return withCatalogProbe(ctx, s.home, program, append(args, "acp"), nil, time.Minute,
		func(writer *json.Encoder, reader *bufio.Scanner) *chatCatalog {
			call := acpCatalogCaller(writer, reader)
			capabilities, err := acp.ReadCapabilities(call("cursor-init", "initialize", acpInitialize("cursor")))
			if err != nil {
				return nil
			}
			if slices.Contains(capabilities.AuthMethods, "cursor_login") &&
				call("cursor-auth", "authenticate", map[string]string{"methodId": "cursor_login"}) == nil {
				return nil
			}
			models := cursorModelList(call("cursor-models", "cursor/list_available_models", map[string]any{}))
			if len(models) == 0 {
				return nil
			}
			return &chatCatalog{Models: models}
		})
}

func cursorModelList(raw json.RawMessage) []chatModel {
	var result struct {
		Models []struct {
			Value, Name   string
			Description   *string
			ConfigOptions json.RawMessage
		}
	}
	if json.Unmarshal(raw, &result) != nil {
		return nil
	}
	models := make([]chatModel, 0, len(result.Models))
	for _, entry := range result.Models {
		if entry.Value == "" {
			continue
		}
		model := chatModel{ID: entry.Value, Label: entry.Name, Description: entry.Description, Efforts: []string{}, AutoMode: entry.Value == "auto"}
		if model.Label == "" {
			model.Label = model.ID
		}
		for _, option := range acp.ReadConfig(entry.ConfigOptions) {
			if option.Category == "thought_level" {
				model.DefaultEffort = option.CurrentValue
				for _, level := range option.Values {
					model.Efforts = append(model.Efforts, level.Value)
				}
			}
		}
		models = append(models, model)
	}
	return models
}

func (s *Server) cursorLaunch(ctx context.Context, launch store.ChatLaunch, options taskChatOptions) (string, []string, acpLaunch, error) {
	prepared := acpLaunch{servers: []acp.MCPServer{}}
	program, args, err := requireCursor(ctx, s.home)
	if err != nil {
		return "", nil, prepared, err
	}
	if len(launch.References) > 0 {
		return "", nil, prepared, protocol.Reject("cursor-permissions-unavailable", "Cursor CLI 尚不能保护只读参考目录")
	}
	args = cursorChatArgs(args, launch, options)
	servers, err := s.agentMCPServers(ctx, launch, options)
	if err != nil {
		return "", nil, prepared, err
	}
	for _, server := range servers {
		flags := server.Args
		if server.Name == "helico" {
			prepared.ready = filepath.Join(s.dataHome, "sessions", launch.ConversationID, launch.StageID+"-cursor-mcp.json")
			flags = append(flags, "--ready-file", prepared.ready)
		}
		prepared.servers = append(prepared.servers, acp.MCPServer{
			Name: server.Name, Command: server.Command, Args: flags, Env: []acp.MCPEnvVar{},
		})
	}
	if prepared.ready == "" {
		return "", nil, prepared, protocol.Reject("cursor-mcp-unavailable", "Cursor 需要 helico MCP 配置")
	}
	return program, args, prepared, nil
}

func cursorChatArgs(args []string, launch store.ChatLaunch, options taskChatOptions) []string {
	base := options.knowledge
	if base != nil && !base.Write {
		base = nil
	}
	args = acpIncludeDirectories(args, "--add-dir", launch, base)
	if options.skills != "" {
		args = append(args, "--add-dir", options.skills)
	}
	return append(args, "acp")
}

func cursorTool(update acpToolUpdate) acpToolUpdate {
	var input struct {
		Tool, ToolName, ProviderIdentifier string
		InternalTool                       string `json:"_toolName"`
		Args                               json.RawMessage
	}
	if json.Unmarshal(update.RawInput, &input) != nil {
		return update
	}
	switch {
	case input.ProviderIdentifier != "" && input.ToolName != "":
		update.Name = input.ProviderIdentifier + "." + input.ToolName
		if len(input.Args) > 0 {
			update.RawInput = input.Args
		}
	case input.InternalTool == "task":
		update.Name = "Task"
	case input.ToolName != "":
		update.Name = input.ToolName
	case input.Tool != "":
		update.Name = input.Tool
	}
	return update
}
