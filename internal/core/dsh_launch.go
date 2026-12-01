package core

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"helico/internal/agents/acp"
	"helico/internal/agents/cli"
	"helico/internal/protocol"
	"helico/internal/store"
)

var dshRelease = regexp.MustCompile(`^\d+\.\d+\.\d+(?:-[\w.-]+)?$`)

type dshCommand struct {
	program string
	args    []string
}

func resolveDSH(launcher string, paths []string) dshCommand {
	program, args := cli.ExternalNode(launcher, paths, filepath.Join("@deepseek-ai", "dsh", "lib", "bin.js"))
	return dshCommand{program: program, args: args}
}

func (command dshCommand) version(ctx context.Context) cli.Check {
	if command.program == "" {
		return cli.Check{Status: "unverified", Reason: optionalText("probe-failed")}
	}
	check, printed := cli.RunVersion(ctx, command.program, "", nil, 15*time.Second, command.args...)
	version := strings.TrimPrefix(strings.TrimSpace(printed), "v")
	if !dshRelease.MatchString(version) {
		return cli.Check{Status: "unverified", Reason: optionalText("probe-failed")}
	}
	check.Version = &version
	return check
}

func requireDSH(ctx context.Context) (dshCommand, error) {
	paths := filepath.SplitList(os.Getenv("PATH"))
	launcher := cli.Find("dsh", paths)
	if launcher == "" {
		return dshCommand{}, protocol.Reject("dsh-cli-missing", "未找到 DeepSeek Harness，请安装后重新检测")
	}
	command := resolveDSH(launcher, paths)
	if version := command.version(ctx).Version; version == nil || *version != dshCompatibleVersion {
		return dshCommand{}, protocol.Reject("dsh-version-incompatible", "请安装 DeepSeek Harness "+dshCompatibleVersion+"，其他版本尚未验证兼容")
	}
	return command, nil
}

func (s *Server) dshLaunch(ctx context.Context, launch store.ChatLaunch, options taskChatOptions, allowBypass bool) ([]string, acpLaunch, error) {
	protectedNotes := options.knowledge != nil && !options.knowledge.Write
	modes := chatPermissionModes("dsh", launch.PlanOnly, launch.WorkspaceReadOnly, allowBypass && len(launch.References) == 0 && !protectedNotes)
	if !slices.Contains(modes, options.PermissionMode) {
		return nil, acpLaunch{}, protocol.Reject("chat-option-invalid", "此阶段的 DeepSeek Harness 不支持 "+options.PermissionMode)
	}
	home := filepath.Join(s.dataHome, "dsh-runtime")
	userHome, err := filepath.Abs(s.cliHistoryHome("dsh"))
	if err != nil {
		return nil, acpLaunch{}, err
	}
	// Older transcripts can restore permission state. Remove the effectful tools
	// at registration time so a resume cannot reopen them via stored permissions.
	overlay := []map[string]any{
		{"id": "session-persistence-jsonl", "config": map[string]string{"root": filepath.Join(userHome, "sessions")}},
		{"id": "credentials", "config": map[string]string{"path": filepath.Join(userHome, ".credentials.yaml")}},
		{"id": "sandbox-policy", "config": map[string]string{"mode": "read-only"}},
		{"id": "approval", "config": map[string]string{"policy": "never"}},
		{"id": "permission", "config": map[string]any{"defaultPreset": "read-only", "presets": map[string]any{
			"read-only": map[string]string{"sandbox": "read-only", "approval": "never"},
		}}},
		{"id": "tool-fs", "config": map[string]bool{"write": false, "edit": false, "applyPatch": false}},
	}
	for _, id := range []string{
		"tool-bash", "tool-pwsh", "tool-jobs", "tool-plugin-manager",
		"tool-agent-team", "tool-subagent-control", "tool-subagent", "tool-subagent-fork",
		"tool-workflow", "tool-todo", "tool-goal", "plan-mode",
	} {
		overlay = append(overlay, map[string]any{"id": id, "disabled": true})
	}
	skillConfig := map[string]any{"dshHome": userHome}
	if options.skills != "" {
		skillConfig["customSkillDirs"] = []string{agentSkillDirectory(options.skills)}
	}
	overlay = append(overlay, map[string]any{"id": "skill-filesystem", "config": skillConfig})
	prepared := acpLaunch{
		env:     map[string]string{"DSH_HOME": home, "DSH_PERMISSION_MODE": "read-only", "DSH_TELEMETRY_DISABLED": "1"},
		servers: []acp.MCPServer{},
	}
	if provider := options.provider; provider != nil {
		const keyName = "HELICO_MODEL_PROVIDER_KEY"
		route := provider.route
		prepared.env[keyName] = provider.apiKey
		prepared.env["HELICO_MODEL_PROVIDER"] = route.ProviderID
		name := "helico-" + route.ProviderID
		wire, base := "openai-completions", strings.TrimRight(route.BaseURL, "/")
		headers := make(map[string]any, len(route.Headers))
		for name, value := range route.Headers {
			headers[name] = value
		}
		switch route.Wire {
		case "anthropic":
			wire = "anthropic-messages"
			base = strings.TrimSuffix(strings.TrimSuffix(base, "/messages"), "/v1")
			if route.Anthropic != nil && route.Anthropic.Auth == "auth_token" {
				// DSH evaluates Cordis profile expressions in the child process.
				headers["authorization"] = &yaml.Node{
					Kind: yaml.ScalarNode, Tag: "!!js", Style: yaml.TaggedStyle | yaml.DoubleQuotedStyle,
					Value: "'Bearer ' + process.env." + keyName,
				}
			}
		case "openai-responses":
			wire = "openai-responses"
		}
		modelViews := route.catalog("dsh")
		models := make([]map[string]any, 0, len(route.Models))
		for index, model := range route.Models {
			input := []string{"text"}
			if isTrue(model.Images) {
				input = append(input, "image")
			}
			contextWindow, output := 128000, 16384
			if model.ContextWindow != nil {
				contextWindow = *model.ContextWindow
			}
			if model.MaxOutput != nil {
				output = *model.MaxOutput
			}
			var reasoning any = false
			if levels := modelViews[index].Efforts; len(levels) > 0 {
				values := make(map[string]string, len(levels))
				for _, level := range levels {
					values[level] = level
				}
				reasoning = values
			}
			models = append(models, map[string]any{"id": model.ID, "name": modelViews[index].Label, "input": input,
				"contextWindow": contextWindow, "maxTokens": output, "reasoningEfforts": reasoning})
		}
		profile := map[string]any{"displayName": route.Name, "apiKeyEnv": keyName, "api": wire, "baseURL": base, "models": models}
		if len(headers) > 0 {
			profile["headers"] = headers
		}
		overlay = append(overlay,
			map[string]any{"id": "llm-pi-ai", "config": map[string]any{"providers": map[string]any{name: profile}}},
			map[string]any{"id": "acp", "config": map[string]string{"provider": name, "model": route.DefaultModel}},
		)
	}
	// Start with the least-privileged tool configuration. Expose additional
	// tools through the stage-scoped MCP server where core authorizes each call.
	mcpOptions := options
	mcpOptions.PermissionMode = "readOnly"
	servers, err := s.agentMCPServers(ctx, launch, mcpOptions)
	if err != nil {
		return nil, acpLaunch{}, err
	}
	if options.PermissionMode != "readOnly" && len(servers) == 0 {
		return nil, acpLaunch{}, protocol.Reject("agent-start-failed", "此 DeepSeek Harness 模式需要 helico-mcp")
	}
	for _, server := range servers {
		if server.Name != "helico" {
			args := server.Args
			if args[len(args)-1] == "--read-only" {
				args = args[:len(args)-1]
			}
			args = append(args, "--conversation", launch.ConversationID, "--dsh-stage", launch.StageID)
			overlay = append(overlay, dshMCPOverlay("helico-user-"+server.Name, server.Name, server.Command, args, launch.CWD, false))
			continue
		}
		args := append(server.Args, "--dsh-stage", launch.StageID)
		if !launch.PlanOnly && !launch.WorkspaceReadOnly {
			args = slices.DeleteFunc(args, func(arg string) bool { return arg == "--plan-only" })
		}
		overlay = append(overlay, dshMCPOverlay("helico", "helico", server.Command, args, launch.CWD, true))
		prepared.ready = filepath.Join(s.dataHome, "sessions", launch.ConversationID, launch.StageID+"-dsh-mcp.json")
		args = []string{"--home", s.dataHome, "--tool-set", "dsh-interaction",
			"--conversation", launch.ConversationID, "--dsh-stage", launch.StageID,
			"--ready-file", prepared.ready, "--ready-on-list"}
		if launch.PlanOnly {
			args = append(args, "--plan-only")
		} else if !launch.WorkspaceReadOnly {
			args = append(args, "--dsh-write-tools")
			prepared.dshModeControl = true
		}
		overlay = append(overlay, dshMCPOverlay("helico-interaction", "helico_interaction", server.Command, args, launch.CWD, true))
	}
	patch := filepath.Join(s.dataHome, "sessions", launch.ConversationID, "dsh-"+launch.StageID+".yml")
	if err := os.MkdirAll(filepath.Dir(patch), 0700); err != nil {
		return nil, acpLaunch{}, err
	}
	data, err := yaml.Marshal(overlay)
	if err != nil {
		return nil, acpLaunch{}, err
	}
	if err := os.WriteFile(patch, data, 0600); err != nil {
		return nil, acpLaunch{}, err
	}
	return []string{"--profile", "acp", "--patch", patch}, prepared, nil
}

func dshMCPOverlay(id, name, command string, args []string, cwd string, required bool) map[string]any {
	// Standard ACP MCP declarations have no timeout field. Mount these servers
	// in the one-session DSH process so user approval can outlast an ACP call.
	const interactionTimeout = int((24 * time.Hour) / time.Millisecond)
	return map[string]any{"insert": []map[string]any{{
		"id": id, "name": "@deepseek-ai/dsh-mcp-client",
		"config": map[string]any{
			"transport": "stdio", "serverName": name, "command": command,
			"args": args, "cwd": cwd, "startupTimeoutMs": 10000,
			"toolCallTimeoutMs": interactionTimeout, "failOnStartupError": required,
		},
	}}}
}
