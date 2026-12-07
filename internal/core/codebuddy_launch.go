package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"helico/internal/agents/acp"
	"helico/internal/agents/cli"
	"helico/internal/protocol"
	"helico/internal/store"
)

func codeBuddyTool(update acpToolUpdate) acpToolUpdate {
	title := update.Title
	if update.Meta.CodeBuddyToolName != "" {
		title = update.Meta.CodeBuddyToolName
	}
	switch title {
	case "ExitPlanMode":
		update.Name = title
	case "Bash":
		update.Kind = "execute"
	case "Write", "Edit", "MultiEdit":
		update.Kind = "edit"
	case "Agent":
		update.Name = "Task"
	default:
		if strings.HasPrefix(title, "mcp__") {
			update.Name = acpMCPToolName.ReplaceAllString(title, "${1}.")
		}
	}
	return update
}

func codeBuddyCommand(path string, paths []string) (string, []string) {
	entry := filepath.Join("@tencent-ai", "codebuddy-code", "bin", "codebuddy")
	return cli.ExternalNode(path, paths, entry)
}

func probeCodeBuddyEnvironment(ctx context.Context, paths []string, home string, check environmentCheck, agent detectedAgent) (environmentCheck, detectedAgent) {
	path := cli.Find("codebuddy", paths)
	if path != "" {
		program, args := codeBuddyCommand(path, paths)
		versionCheck := cli.Check{Status: "unverified", Reason: optionalText("probe-failed")}
		if program != "" {
			var printed string
			versionCheck, printed = cli.RunVersion(ctx, program, "", nil, 10*time.Second, args...)
			versionCheck.Version = optionalText(cli.ParseVersion(printed))
		}
		check.Path, check.Version, check.Status = &path, versionCheck.Version, "ok"
		if versionCheck.Version == nil {
			check.Status, check.Problem = "unknown", "probe-failed"
		} else {
			check.setAuth(codeBuddyAuth(home))
		}
		agent.CLICheck = &versionCheck
		agent.Locations = append(agent.Locations, agentLocation{Source: "cli", Path: path})
	}
	if alias := cli.Find("cbc", paths); alias != "" {
		agent.Locations = append(agent.Locations, agentLocation{Source: "cli", Path: alias})
	}
	return check, agent
}

func requireCodeBuddy() (string, []string, error) {
	paths := filepath.SplitList(os.Getenv("PATH"))
	path := cli.Find("codebuddy", paths)
	if path == "" {
		return "", nil, protocol.Reject("codebuddy-cli-missing", "未找到 CodeBuddy Code，请安装后重新检测")
	}
	program, args := codeBuddyCommand(path, paths)
	if program == "" {
		return "", nil, protocol.Reject("codebuddy-cli-missing", "无法启动 CodeBuddy Code，请检查 npm 安装目录和 Node.js")
	}
	return program, args, nil
}

func (s *Server) codeBuddyLaunch(ctx context.Context, launch store.ChatLaunch, options taskChatOptions) (string, []string, acpLaunch, error) {
	prepared := acpLaunch{servers: []acp.MCPServer{}}
	program, args, err := requireCodeBuddy()
	if err != nil {
		return "", nil, prepared, err
	}
	// Native edit approval modes may execute writes before an ACP request.
	if len(launch.References) > 0 {
		return "", nil, prepared, protocol.Reject("codebuddy-permissions-unavailable", "CodeBuddy Code 尚不能保护只读参考目录")
	}
	servers, err := s.agentMCPServers(ctx, launch, options)
	if err != nil {
		return "", nil, prepared, err
	}
	for _, server := range servers {
		prepared.servers = append(prepared.servers, acp.MCPServer{
			Name: server.Name, Command: server.Command, Args: server.Args, Env: []acp.MCPEnvVar{
				{Name: "CODEBUDDY_API_KEY"}, {Name: "CODEBUDDY_AUTH_TOKEN"},
			},
		})
	}
	args = acpIncludeDirectories(append(args, "--acp"), "--add-dir", launch, options.knowledge)
	return program, args, prepared, nil
}
