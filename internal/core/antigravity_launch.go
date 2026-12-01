package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"

	"helico/internal/agents/acp"
	"helico/internal/agents/antigravity"
	"helico/internal/protocol"
	"helico/internal/store"
)

var antigravityModes = map[string]string{"ask": "default", "acceptEdits": "auto_edit", "bypass": "yolo"}

func antigravityTokenFile(home string) string {
	gemini := os.Getenv("GEMINI_HOME")
	if gemini == "" {
		gemini = filepath.Join(home, ".gemini")
	}
	return filepath.Join(gemini, "antigravity-acp", "acp_token.json")
}

func antigravitySignedIn(home string) bool {
	info, err := os.Stat(antigravityTokenFile(home))
	return err == nil && info.Mode().IsRegular()
}

func antigravityOptions() ([]string, map[string]string) {
	args := []string{}
	if runtime.GOOS == "linux" {
		args = append(args, "--uid=")
	}
	return args, map[string]string{"PYTHONUNBUFFERED": "1", "AGY_ACP_FORCE_FILE_STORAGE": "1"}
}

func (s *Server) antigravityLaunch(ctx context.Context, launch store.ChatLaunch, options taskChatOptions) (string, []string, acpLaunch, error) {
	prepared := acpLaunch{servers: []acp.MCPServer{}}
	if !antigravity.Supported() {
		return "", nil, prepared, protocol.Reject("antigravity-unsupported", "Antigravity ACP 服务不支持这台电脑的系统或架构")
	}
	program := antigravity.Executable(s.dataHome)
	if program == "" {
		return "", nil, prepared, protocol.Reject("antigravity-missing", "未安装 Antigravity ACP 服务，请在 设置 → 外部智能体 里下载")
	}
	if launch.PlanOnly || launch.WorkspaceReadOnly || len(launch.References) > 0 {
		return "", nil, prepared, protocol.Reject("antigravity-permissions-unavailable", "Antigravity ACP 暂不支持只读阶段或受保护的参考目录")
	}
	args, env := antigravityOptions()
	prepared.env = env
	servers, err := s.agentMCPServers(ctx, launch, options)
	if err != nil {
		return "", nil, prepared, err
	}
	for _, server := range servers {
		prepared.servers = append(prepared.servers, acp.MCPServer{
			Name: server.Name, Command: server.Command, Args: server.Args, Env: []acp.MCPEnvVar{},
		})
	}
	return program, args, prepared, nil
}

func antigravityTool(update acpToolUpdate) acpToolUpdate {
	var input map[string]json.RawMessage
	if json.Unmarshal(update.RawInput, &input) != nil {
		return update
	}
	var output map[string]json.RawMessage
	for _, key := range []string{"CommandLine", "command_line", "commandLine"} {
		if value := input[key]; value != nil {
			output = map[string]json.RawMessage{"command": value}
			break
		}
	}
	if output == nil {
		return update
	}
	for _, key := range []string{"Cwd", "working_dir", "workingDir", "cwd"} {
		if value := input[key]; value != nil {
			output["cwd"] = value
			break
		}
	}
	update.RawInput = encodeJSON(output)
	return update
}
