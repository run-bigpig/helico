package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"time"

	"helico/internal/agents/claude"
	"helico/internal/attachments"
	"helico/internal/backend"
	"helico/internal/channels"
	"helico/internal/daemon"
	"helico/internal/protocol"
	"helico/internal/store"
)

const claudeMaxImageBytes = 5 * 1024 * 1024

func (s *Server) lockedClaudeArgs(launch store.ChatLaunch, options taskChatOptions, resume *string) ([]string, error) {
	binary, err := backend.CompanionPath("helico-mcp")
	if err != nil {
		return nil, err
	}
	servers := map[string]agentMCPServer{"helico": {
		Type: "stdio", Command: binary,
		Args: []string{"--home", s.dataHome, "--conversation", launch.ConversationID, "--tool-set", "channel"},
	}}
	var allowed []string
	for _, tool := range channels.ChannelTools() {
		allowed = append(allowed, "mcp__helico__"+tool.Name)
	}
	session := claude.SessionOptions{Model: options.Model, Effort: options.Effort, Resume: resume}
	config := encodeJSON(map[string]any{"mcpServers": servers})
	return claude.ChannelArgs(session, launch.ChannelInstructions, allowed, config), nil
}

func (s *Server) claudeArgs(ctx context.Context, launch store.ChatLaunch, options taskChatOptions, allowBypass bool, resume *string) ([]string, error) {
	launchOptions := claude.LaunchOptions{
		SessionOptions: claude.SessionOptions{Model: options.Model, Effort: options.Effort, Resume: resume},
		Mode:           claudeModes[options.PermissionMode], AllowBypass: allowBypass,
		PlanOnly: launch.PlanOnly, ReadOnly: launch.WorkspaceReadOnly,
		CWD: launch.CWD, Projects: launch.Projects, References: launch.References, Readable: launch.Readable,
		Skills: options.skills,
	}
	if options.fork != nil {
		launchOptions.Fork = &claude.Fork{At: options.fork.at, SessionID: options.fork.claudeID}
	}
	if profile, err := readAgentProfile(launch.Profile); err == nil && profile.Name != "" {
		launchOptions.Instructions = append(launchOptions.Instructions, "你是用户配置的智能体「"+profile.Name+"」。\n"+profile.Instructions)
	}
	if base := options.knowledge; base != nil {
		launchOptions.Knowledge = &claude.KnowledgeDirectory{Path: base.Path, Write: base.Write}
		launchOptions.Instructions = append(launchOptions.Instructions, base.note())
	}
	servers, err := s.agentMCPServers(ctx, launch, options)
	if err != nil {
		return nil, err
	}
	if len(servers) > 0 {
		config := make(map[string]agentMCPServer, len(servers))
		for _, server := range servers {
			config[server.Name] = server
		}
		launchOptions.MCPConfig = encodeJSON(map[string]any{"mcpServers": config})
		launchOptions.MCPReadTools = make([]string, 0, len(helicoMCPReadTools))
		for _, tool := range helicoMCPReadTools {
			launchOptions.MCPReadTools = append(launchOptions.MCPReadTools, "mcp__helico__"+tool)
		}
	}
	if settings, _, err := loadChatSettings(filepath.Join(s.dataHome, "chat-settings.json")); err == nil {
		launchOptions.Chrome = &settings.UserBrowser
	}
	return claude.Args(launchOptions), nil
}

func (s *Server) initializeClaude(ctx context.Context, conn *daemon.Client, stage *chatSession, options taskChatOptions, resume *string) error {
	record := chatRecord{
		Dir: "launch", At: time.Now().UnixMilli(),
		Item: chatItem{"permissionMode": options.PermissionMode},
	}
	if options.Model != nil {
		record.Item["model"] = *options.Model
	}
	if options.Effort != nil {
		record.Effort = *options.Effort
	}
	if resume != nil {
		record.Item["providerSessionId"] = *resume
		if options.fork != nil {
			record.Item["providerSessionId"] = options.fork.claudeID
		}
	}
	stage.mu.Lock()
	err := appendChatRecords(stage.logPath, []chatRecord{record})
	if err == nil {
		err = s.applyChatRecords(ctx, stage, []chatRecord{record})
	}
	stage.mu.Unlock()
	if err != nil {
		return err
	}
	err = s.initializeClaudeProtocol(ctx, conn, stage)
	if err != nil && resume != nil {
		stage.mu.Lock()
		lost := stage.lostClaudeID == *resume
		stage.mu.Unlock()
		if lost {
			return errNativeChatSessionMissing
		}
	}
	return err
}

func (s *Server) initializeClaudeProtocol(ctx context.Context, conn *daemon.Client, stage *chatSession) error {
	fields := map[string]any{"perTaskStopAffordance": true}
	if s.promptSuggestions.Load() && !stage.chat.locked {
		fields["promptSuggestions"] = true
	}
	if err := s.callClaude(ctx, conn, stage, "helico-init", "initialize", fields, nil); err != nil {
		return err
	}
	stage.mu.Lock()
	s.syncClaudePromptSuggestions(ctx, stage)
	stage.mu.Unlock()
	settings, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = s.callClaude(settings, conn, stage, "helico-settings", "get_settings", nil, nil)
	return nil
}

// The setting applies to every active stage. A stage that started without
// suggestions is enabled on its next launch, as older CLIs expect.
func (s *Server) updateClaudePromptSuggestions() {
	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Second)
	defer cancel()
	s.chatSessions.Range(func(_, value any) bool {
		stage := value.(*chatSession)
		if stage.chat.claude == nil {
			return true
		}
		stage.mu.Lock()
		before := stage.suggestion()
		s.syncClaudePromptSuggestions(ctx, stage)
		changed := before != stage.suggestion()
		stage.mu.Unlock()
		if changed {
			s.broadcastConversation(s.ctx, stage.conversationID)
		}
		return true
	})
}

// Called with stage.mu held, including after replay has attached to the daemon.
func (s *Server) syncClaudePromptSuggestions(ctx context.Context, stage *chatSession) {
	chat := stage.chat.claude
	if chat == nil || !chat.initialized || !chat.suggestionsRequested || stage.exited || stage.stopping {
		return
	}
	paused := !s.promptSuggestions.Load()
	if paused {
		chat.suggested = ""
	}
	if chat.suggestionsPaused == paused || stage.source == nil || ctx.Err() != nil {
		return
	}
	id := fmt.Sprintf("helico-suggestions-%d", chat.suggestionPauses+1)
	frame := claude.Request(id, "set_prompt_suggestions_paused", map[string]any{"paused": paused})
	if err := s.sendChatFrame(ctx, stage.source, stage, frame, nil, "", nil, nil); err != nil && ctx.Err() == nil {
		log.Printf("Set Claude prompt suggestions for stage %s: %v", stage.chat.stageID, err)
	}
}

func (s *Server) callClaude(ctx context.Context, conn *daemon.Client, stage *chatSession,
	id, method string, fields map[string]any, validate func() error) error {
	reply := make(chan claude.Response, 1)
	frame := claude.Request(id, method, fields)
	stage.mu.Lock()
	if validate != nil {
		if err := validate(); err != nil {
			stage.mu.Unlock()
			return err
		}
	}
	stage.claudeReplies[id] = reply
	err := s.sendChatFrame(ctx, conn, stage, frame, nil, "", nil, nil)
	stage.mu.Unlock()
	defer func() {
		stage.mu.Lock()
		delete(stage.claudeReplies, id)
		stage.mu.Unlock()
	}()
	if err != nil {
		return err
	}
	select {
	case response, open := <-reply:
		if !open {
			return errors.New("Claude Code exited while " + method + " was pending")
		}
		if response.Subtype != "success" {
			return fmt.Errorf("Claude Code %s: %s", method, response.Error)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-conn.Done():
		return errors.New("daemon disconnected")
	}
}

func (s *Server) chatImagesForAgent(agent string, ids []string) ([]chatImage, error) {
	images := make([]chatImage, 0, len(ids))
	for _, id := range ids {
		if _, err := s.attachments.StoredPath(id); err != nil {
			return nil, err
		}
		info, err := s.attachments.Stat(id)
		if err != nil {
			return nil, err
		}
		if agent == "claude" && info.Size > claudeMaxImageBytes {
			return nil, protocol.Reject("chat-image-too-large", "Claude takes an image up to 5242880 bytes")
		}
		images = append(images, chatImage{ID: id, Width: info.Width, Height: info.Height})
	}
	return images, nil
}

func (s *Server) sendClaudeMessage(ctx context.Context, conn *daemon.Client, stage *chatSession, text, ref string, ids []string, references []json.RawMessage) error {
	user := func(content any) json.RawMessage {
		return encodeJSON(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}})
	}
	logged := user(text)
	wireText := stage.chat.withResumeHistory(text)
	if len(ids) == 0 {
		var wire json.RawMessage
		if wireText != text {
			wire = user(wireText)
		}
		return s.sendChatFrame(ctx, conn, stage, logged, wire, ref, nil, references)
	}
	images, err := s.chatImagesForAgent(stage.chat.agent, ids)
	if err != nil {
		return err
	}
	content := make([]map[string]any, 0, len(ids)+1)
	for _, id := range ids {
		info, err := s.attachments.Stat(id)
		if err != nil {
			return err
		}
		if info.Size > claudeMaxImageBytes {
			return protocol.Reject("chat-image-too-large", "Claude takes an image up to 5242880 bytes")
		}
		bytes := make([]byte, 0, info.Size)
		for len(bytes) < info.Size {
			part, err := s.attachments.Read(id, int64(len(bytes)), min(attachments.MaxChunk, info.Size-len(bytes)))
			if err != nil {
				return err
			}
			if len(part) == 0 {
				return protocol.Reject("attachment-not-found", "the attachment changed before delivery")
			}
			bytes = append(bytes, part...)
		}
		content = append(content, map[string]any{
			"type": "image", "source": map[string]any{"type": "base64", "media_type": info.MIME, "data": bytes},
		})
	}
	if wireText != "" {
		content = append(content, map[string]any{"type": "text", "text": wireText})
	}
	return s.sendChatFrame(ctx, conn, stage, logged, user(content), ref, images, references)
}
