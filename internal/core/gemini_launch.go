package core

import (
	"context"
	"path/filepath"

	"helico/internal/agents/acp"
	"helico/internal/protocol"
	"helico/internal/store"
)

var geminiModes = map[string]string{
	"ask": "default", "acceptEdits": "autoEdit", "plan": "plan", "bypass": "yolo",
}

func (s *Server) geminiLaunch(ctx context.Context, launch store.ChatLaunch, options taskChatOptions) (string, []string, acpLaunch, error) {
	prepared := acpLaunch{servers: []acp.MCPServer{}}
	program, args, err := requireGemini(ctx)
	if err != nil {
		return "", nil, prepared, err
	}
	if !geminiSignedIn(s.home) {
		return "", nil, prepared, protocol.Reject("gemini-sign-in-required", "请先在终端运行 gemini 登录 Google 账号，或设置 GEMINI_API_KEY")
	}
	// Gemini can auto-approve writes without an ACP permission request.
	if len(launch.References) > 0 {
		return "", nil, prepared, protocol.Reject("gemini-permissions-unavailable", "Gemini CLI 尚不能保护只读参考目录")
	}
	args = acpIncludeDirectories(append(args, "--acp", "--skip-trust"), "--include-directories", launch, options.knowledge)
	servers, err := s.agentMCPServers(ctx, launch, options)
	if err != nil {
		return "", nil, prepared, err
	}
	for _, server := range servers {
		flags := server.Args
		if server.Name == "helico" {
			prepared.ready = filepath.Join(s.dataHome, "sessions", launch.ConversationID, launch.StageID+"-gemini-mcp.json")
			flags = append(flags, "--ready-file", prepared.ready, "--ready-on-list")
		}
		prepared.servers = append(prepared.servers, acp.MCPServer{
			Name: server.Name, Command: server.Command, Args: flags, Env: []acp.MCPEnvVar{
				{Name: "GEMINI_API_KEY"}, {Name: "GOOGLE_API_KEY"}, {Name: "GOOGLE_APPLICATION_CREDENTIALS"},
			},
		})
	}
	if base := options.knowledge; base != nil && !base.Write {
		program, args, err = mountReadOnlyVault(program, args, base.Path)
	}
	return program, args, prepared, err
}
