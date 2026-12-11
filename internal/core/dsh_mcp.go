package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"helico/internal/mcp"
	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) prepareDSHMCPApproval(conversation store.Conversation, stage *chatSession, call *protocol.DSHMCPCall) (string, chatAsk, error) {
	if call == nil || call.Server != "helico" && !mcp.ValidServerName(call.Server) || len(call.Tool) == 0 || len(call.Tool) > 128 ||
		strings.ContainsFunc(call.Tool, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.')
		}) {
		return "", chatAsk{}, invalid("invalid DSH MCP tool call")
	}
	mode := stage.chat.permission
	if conversation.PlanOnly || conversation.WorkspaceReadOnly || discussionModeRestrictsTools(conversation) ||
		!stage.chat.dshModeControl || mode != "ask" && mode != "acceptEdits" &&
		!(mode == "bypass" && conversation.AllowBypass && len(stage.chat.references) == 0) {
		return "", chatAsk{}, protocol.Reject("mcp-readonly", "this MCP tool is unavailable in DSH read-only and planning modes")
	}
	if call.Server != "helico" {
		var profile struct{ MCPServers *[]string }
		if err := json.Unmarshal(conversation.Profile, &profile); err != nil {
			return "", chatAsk{}, err
		}
		servers, err := s.mcpServers.List()
		if err != nil {
			return "", chatAsk{}, err
		}
		allowed := (profile.MCPServers == nil || slices.Contains(*profile.MCPServers, call.Server)) &&
			slices.ContainsFunc(servers, func(server mcp.Server) bool {
				return server.Name == call.Server && server.Enabled && slices.Contains(server.Agents, "dsh")
			})
		if !allowed {
			return "", chatAsk{}, protocol.Reject("mcp-unavailable", "this MCP server is unavailable in the current DSH conversation")
		}
	}
	digest := sha256.Sum256(encodeJSON(call))
	return mode, chatAsk{
		Kind: "dsh-mcp", Title: call.Server + "/" + call.Tool,
		Detail: protocol.ClipText(string(call.Arguments), 2000), Digest: hex.EncodeToString(digest[:]),
	}, nil
}
