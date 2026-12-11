package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"

	"helico/internal/agents/codex"
	"helico/internal/backend"
	"helico/internal/mcp"
	"helico/internal/store"
)

var helicoMCPReadTools = []string{
	"show_preview", "browser_snapshot", "browser_screenshot", "browser_scroll", "browser_wait", "browser_console",
	"browser_tabs", "browser_downloads", "browser_bookmarks", "terminal_read", "terminal_stop",
	"history_list", "history_read", "user_todo_list", "user_todo_add", "user_todo_check",
}

func (s *Server) codexMCPServers(ctx context.Context, launch store.ChatLaunch, options taskChatOptions) ([]codex.MCPServer, error) {
	servers, err := s.agentMCPServers(ctx, launch, options)
	if err != nil {
		return nil, err
	}
	configs := make([]codex.MCPServer, 0, len(servers))
	for _, server := range servers {
		configs = append(configs, codex.MCPServer{Name: server.Name, Command: server.Command, Args: server.Args})
	}
	return configs, nil
}

type agentMCPServer struct {
	Name    string   `json:"-"`
	Type    string   `json:"type"`
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

func (s *Server) agentMCPServers(ctx context.Context, launch store.ChatLaunch, options taskChatOptions) ([]agentMCPServer, error) {
	binary, err := backend.CompanionPath("helico-mcp")
	if err != nil {
		return nil, err
	}
	program, err := os.Stat(binary)
	if os.IsNotExist(err) || err == nil && !program.Mode().IsRegular() {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var profile struct{ MCPServers *[]string }
	_ = json.Unmarshal(launch.Profile, &profile)
	readOnly := launch.PlanOnly || launch.WorkspaceReadOnly || options.PermissionMode == "readOnly"
	noTodos := false
	if conversation, err := s.db.Conversation(ctx, launch.ConversationID); err == nil {
		if len(launch.Profile) == 0 || string(launch.Profile) == "null" {
			_ = json.Unmarshal(conversation.Profile, &profile)
		}
		readOnly = readOnly || conversation.WorkspaceReadOnly || discussionModeRestrictsTools(conversation)
		noTodos = conversation.DiscussionID != nil || conversation.ParentConversationID != nil || conversation.SquadRunID != nil
	}

	config := []agentMCPServer{}
	common := []string{"--home", s.dataHome}
	builtin := append(slices.Clone(common), "--conversation", launch.ConversationID)
	settings, _, settingsErr := loadChatSettings(filepath.Join(s.dataHome, "chat-settings.json"))
	if readOnly {
		builtin = append(builtin, "--plan-only")
	}
	if noTodos || settingsErr != nil || !settings.UserTodos {
		builtin = append(builtin, "--no-todos")
	}
	if settingsErr == nil && settings.ReadHistory {
		builtin = append(builtin, "--history")
	}
	config = append(config, agentMCPServer{Name: "helico", Type: "stdio", Command: binary, Args: builtin})

	servers, err := s.mcpServers.List()
	if err != nil {
		return nil, err
	}
	for _, server := range servers {
		if !server.Enabled || !mcp.ValidServerName(server.Name) || !slices.Contains(server.Agents, launch.Agent) ||
			profile.MCPServers != nil && !slices.Contains(*profile.MCPServers, server.Name) {
			continue
		}
		flags := append(slices.Clone(common), "--run", server.Name)
		if readOnly {
			flags = append(flags, "--read-only")
		}
		config = append(config, agentMCPServer{Name: server.Name, Type: "stdio", Command: binary, Args: flags})
	}
	return config, nil
}
