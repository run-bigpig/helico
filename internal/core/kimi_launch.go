package core

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"

	"helico/internal/agents/acp"
	"helico/internal/protocol"
	"helico/internal/store"
)

var kimiModes = map[string]string{"ask": "default", "plan": "plan", "auto": "auto", "bypass": "yolo"}
var acpMCPToolName = regexp.MustCompile(`^mcp__(.+?)__`)

func (s *Server) kimiLaunch(ctx context.Context, launch store.ChatLaunch, options taskChatOptions) (string, []string, acpLaunch, error) {
	prepared := acpLaunch{servers: []acp.MCPServer{}}
	program, args, err := requireKimi(ctx)
	if err != nil {
		return "", nil, prepared, err
	}
	// Kimi's automatic modes can execute edits without an ACP permission request.
	if len(launch.References) > 0 {
		return "", nil, prepared, protocol.Reject("kimi-permissions-unavailable", "Kimi Code 尚不能保护只读参考目录")
	}
	servers, err := s.agentMCPServers(ctx, launch, options)
	if err != nil {
		return "", nil, prepared, err
	}
	for _, server := range servers {
		prepared.servers = append(prepared.servers, acp.MCPServer{
			Name: server.Name, Command: server.Command, Args: server.Args, Env: []acp.MCPEnvVar{
				{Name: "KIMI_API_KEY"}, {Name: "KIMI_MODEL_API_KEY"},
			},
		})
	}
	args = append(args, "acp")
	if base := options.knowledge; base != nil && !base.Write {
		program, args, err = mountReadOnlyVault(program, args, base.Path)
	}
	return program, args, prepared, err
}

func acpToolFromTitle(update acpToolUpdate) acpToolUpdate {
	switch update.Title {
	case "Agent", "AgentSwarm":
		update.Name = "Task"
	default:
		if strings.HasPrefix(update.Title, "mcp__") {
			update.Name = acpMCPToolName.ReplaceAllString(update.Title, "${1}.")
		}
	}
	return update
}

func kimiApprovalText(tool acpToolUpdate) string {
	var blocks []struct {
		Type    string
		Content acpContent
	}
	if json.Unmarshal(tool.Content, &blocks) == nil {
		for _, block := range blocks {
			if block.Type == "content" && block.Content.Type == "text" && block.Content.Text != "" {
				return block.Content.Text
			}
		}
	}
	return ""
}
