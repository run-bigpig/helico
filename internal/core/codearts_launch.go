package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"helico/internal/agents/acp"
	"helico/internal/backend"
	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) codeArtsLaunch(ctx context.Context, launch store.ChatLaunch, options taskChatOptions) (string, []string, acpLaunch, error) {
	prepared := acpLaunch{}
	// Build only uses the vendor's policy when there are no protected references.
	// The other modes need a policy that runs before native tools execute.
	if options.PermissionMode != "ask" || launch.PlanOnly || launch.WorkspaceReadOnly || len(launch.References) != 0 {
		return "", nil, prepared, protocol.Reject("codearts-permissions-unavailable", "码道目前仅支持没有只读参考目录的 Build 会话")
	}
	_, vendor := findCodeArts(filepath.SplitList(os.Getenv("PATH")), s.home)
	if vendor == "" {
		return "", nil, prepared, protocol.Reject("codearts-cli-missing", "未找到码道 CLI，请安装后重新检测")
	}
	if !codeArtsHasAccessKey() {
		return "", nil, prepared, protocol.Reject("codearts-not-signed-in", "请先配置码道的华为云访问密钥 CODEARTS_CLI_AK 和 CODEARTS_CLI_SK")
	}
	program, err := backend.CompanionPath("helico-helper")
	if err != nil {
		return "", nil, prepared, err
	}
	servers, err := s.agentMCPServers(ctx, launch, options)
	if err != nil {
		return "", nil, prepared, err
	}
	prepared.env, prepared.servers = codeArtsEnvironment(s.home), []acp.MCPServer{}
	if options.skills != "" {
		const key = "OPENCODE_CONFIG_CONTENT"
		config, _ := object(json.RawMessage(os.Getenv(key)))
		if config == nil {
			config = make(map[string]json.RawMessage)
		}
		skills, _ := object(config["skills"])
		if skills == nil {
			skills = make(map[string]json.RawMessage)
		}
		skills["paths"] = encodeJSON([]string{agentSkillDirectory(options.skills)})
		config["skills"] = encodeJSON(skills)
		prepared.env[key] = string(encodeJSON(config))
	}
	for _, server := range servers {
		credentials := []acp.MCPEnvVar{
			{Name: "CODEARTS_CLI_AK"}, {Name: "CODEARTS_CLI_SK"}, {Name: "HW_ACCESS_KEY"}, {Name: "HW_SECRET_KEY"},
			{Name: "CODEARTS_SERVER_USERNAME"}, {Name: "CODEARTS_SERVER_PASSWORD"},
		}
		prepared.servers = append(prepared.servers, acp.MCPServer{
			Name: server.Name, Command: server.Command, Args: server.Args, Env: credentials,
		})
	}
	return program, []string{"codearts-bridge", "--codearts", vendor}, prepared, nil
}
