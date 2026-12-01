package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/channels"
	"helico/internal/daemon"
	"helico/internal/protocol"
	"helico/internal/store"
)

func (c *channelService) schedule(ctx context.Context) {
	if !c.canRun {
		return
	}
	queued, err := c.server.db.QueuedChannelTurns(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("Read waiting channel questions: %v", err)
		}
		return
	}
	for _, turn := range queued {
		if c.images[turn.ID] != nil {
			continue
		}
		if err := c.beginTurn(ctx, turn); err != nil && ctx.Err() == nil {
			log.Printf("Claim channel question: %v", err)
		}
	}
}

func (c *channelService) beginTurn(ctx context.Context, turn store.ChannelTurn) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.turns) >= 8 || c.turns[turn.ConversationID] != nil {
		return nil
	}
	channel, err := c.server.db.Channel(ctx, turn.ChannelID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !channel.Enabled {
		return nil
	}
	if err != nil {
		return err
	}
	if !channelToolAllows(store.ChannelToolContext{Asker: turn.Asker, Place: turn.Place, Tenant: turn.Tenant, Direct: turn.Direct}, channel) {
		return c.finishFailure(ctx, turn, channel, protocol.Reject("channel-acl", "提问已超出当前授权范围。"))
	}
	profile, err := c.server.readAgentProfile(ctx, channel.ProfileID)
	if err != nil || !profile.forChannels() || profile.ArchivedAt != nil {
		return c.finishFailure(ctx, turn, channel, protocol.Reject("agent-profile-not-found", "the agent is gone"))
	}
	if !channelAgent(profile.Agent) || profile.Agent == "codex" && profile.ModelProvider != nil {
		return c.finishFailure(ctx, turn, channel, protocol.Reject("agent-no-lockdown", "the selected channel agent configuration is unavailable"))
	}
	if turn.ConversationID != "" {
		if _, err := c.server.db.Conversation(ctx, turn.ConversationID); err != nil {
			var unavailable *protocol.RPCError
			if !errors.As(err, &unavailable) || unavailable.Data == nil || unavailable.Data.Reason != "conversation-not-found" {
				return err
			}
			turn.ConversationID = ""
		}
	}
	launch := store.ChatLaunch{ConversationID: turn.ConversationID}
	if turn.ConversationID == "" {
		id := uuid.NewString()
		cwd := filepath.Join(c.server.dataHome, "sessions", id, "workspace")
		if err := os.MkdirAll(cwd, 0700); err != nil {
			return err
		}
		profile.Capability, profile.DelegationMode = "readOnly", nil
		profile.Skills, profile.MCPServers = []json.RawMessage{}, []string{}
		profile.CallableProfiles, profile.CallableSquads = []string{}, []string{}
		title := protocol.ClipText(strings.Join(strings.Fields(turn.Asker+"："+firstChannelText(turn.Text, "（图片）")), " "), 60)
		launch = store.ChatLaunch{
			ConversationID: id, Agent: profile.Agent, Title: title, TitleLocked: true, Managed: true,
			CWD: cwd, Projects: []string{}, ChatOptions: storedChatOptions(profile.Agent, nil, taskChatOptions{PermissionMode: "readOnly", Model: profile.Model, Effort: profile.Effort}, false),
			ModelProvider: profile.ModelProvider, Profile: encodeJSON(profile), Channel: encodeJSON(map[string]string{
				"channelId": channel.ID, "platform": channel.Platform, "asker": turn.Asker, "place": turn.Place,
			}),
		}
	}
	started, err := c.server.db.StartChannelTurn(ctx, turn, launch, channel.MaxConcurrent)
	if !started {
		if launch.Channel != nil {
			_ = os.Remove(launch.CWD)
			_ = os.Remove(filepath.Dir(launch.CWD))
		}
		return err
	}
	turn.ConversationID = launch.ConversationID
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(channel.TurnTimeoutSec)*time.Second)
	c.turns[turn.ConversationID] = cancel
	c.workers.Go(func() {
		defer cancel()
		defer func() {
			c.mu.Lock()
			delete(c.turns, turn.ConversationID)
			c.mu.Unlock()
			c.changed()
		}()
		c.runTurn(runCtx, turn, channel)
	})
	return nil
}

func (c *channelService) runTurn(ctx context.Context, turn store.ChannelTurn, channel store.SavedChannel) {
	answer, err := c.channelAnswer(ctx, turn)
	if c.server.ctx.Err() != nil {
		return
	}
	endCtx, cancel := context.WithTimeout(c.server.ctx, 10*time.Second)
	defer cancel()
	if err != nil {
		if err := c.finishFailure(endCtx, turn, channel, err); err != nil {
			log.Printf("Save failed channel question: %v", err)
		}
		return
	}
	conversation, _ := c.server.db.Conversation(endCtx, turn.ConversationID)
	hide := []string{c.server.token}
	if account, ok := c.server.channelIdentity(endCtx, conversation); ok {
		hide = append(hide, *account)
	}
	if conversation.ModelProvider != nil {
		if _, key, err := c.server.resolveModelProvider(*conversation.ModelProvider); err == nil && key != "" {
			hide = append(hide, key)
		}
	}
	c.mu.Lock()
	current, err := c.server.db.Channel(endCtx, channel.ID)
	if err != nil {
		c.mu.Unlock()
		return
	}
	if !channelToolAllows(store.ChannelToolContext{Asker: turn.Asker, Place: turn.Place, Tenant: turn.Tenant, Direct: turn.Direct}, current) {
		// Do not send an answer assembled before an owner revoked access.
		if err := c.server.db.FinishChannelTurn(endCtx, turn, store.ChannelTurnResult{State: "failed", Reason: optionalText("channel-acl")}); err != nil {
			log.Printf("Save revoked channel question: %v", err)
		}
		c.mu.Unlock()
		return
	}
	payload, _ := c.channelCredentials(current)
	for _, secret := range payload {
		hide = append(hide, secret)
	}
	answer = firstChannelText(answer, "没有查到可以回答的内容。")
	messages, redacted := channels.AnswerMessages(channel.Platform, strings.Join(append([]string{answer}, turn.Notes...), "\n\n"),
		c.server.home, current.ProjectPaths, hide)
	if redacted {
		messages = append(messages, "（回答里有疑似密钥的内容，已隐藏）")
	}
	err = c.server.db.FinishChannelTurn(endCtx, turn, store.ChannelTurnResult{State: "answered", Messages: messages, Redacted: redacted})
	c.mu.Unlock()
	if err != nil {
		log.Printf("Save channel answer: %v", err)
	}
}

func (c *channelService) channelAnswer(ctx context.Context, turn store.ChannelTurn) (string, error) {
	s := c.server
	conversation, err := s.db.Conversation(ctx, turn.ConversationID)
	if err != nil {
		return "", err
	}
	conn, err := s.readyDaemon(ctx)
	if err != nil {
		if readiness := s.channelReadiness(ctx); readiness.Daemon == "outdated" {
			return "", protocol.Reject("daemon-outdated", "the daemon cannot start a clean pipe")
		}
		return "", err
	}
	conversation, err = s.db.Conversation(ctx, turn.ConversationID)
	if err != nil {
		return "", err
	}
	var stage *chatSession
	if conversation.SessionID != nil {
		if current, ok := s.chatSessions.Load(*conversation.SessionID); ok {
			stage = current.(*chatSession)
			stage.mu.Lock()
			locked, idle := stage.chat.locked, stage.activity() == "idle"
			stage.mu.Unlock()
			if !locked {
				return "", protocol.Reject("agent-no-lockdown", "an existing shared agent session cannot answer channels")
			}
			if !idle {
				if _, err := s.stopChat(ctx, conn, stage); err != nil {
					return "", err
				}
				stage = nil
			}
		}
	}
	if stage == nil {
		profile, err := readAgentProfile(conversation.Profile)
		if err != nil {
			return "", err
		}
		launch := store.ChatLaunch{
			ConversationID: conversation.ID, Agent: conversation.Agent, Title: conversation.Title, TitleLocked: true, Managed: true,
			CWD: conversation.WorkspacePath, Projects: []string{}, References: []string{}, ChatOptions: conversation.StoredChatOptions,
			ChannelInstructions: channelInstructions(profile),
		}
		stages, err := s.db.Stages(ctx, conversation.ID)
		if err != nil {
			return "", err
		}
		var thread *string
		if len(stages) != 0 {
			thread = stages[len(stages)-1].ProviderSessionID
		}
		options := taskChatOptions{PermissionMode: "readOnly", Model: profile.Model, Effort: profile.Effort}
		if launch.Agent == "pi" || launch.Agent == "claude" {
			options.provider, _, err = s.modelProviderForStage(ctx, profile.ModelProvider, conversation.ID, launch.Agent, true)
			if err != nil {
				return "", err
			}
		}
		stage, err = s.launchAgentChat(ctx, conn, launch, options, false, thread)
		if err != nil {
			return "", err
		}
		stage.mu.Lock()
		stage.starting = false
		stage.mu.Unlock()
		conversation, err = s.db.Conversation(ctx, turn.ConversationID)
		if err != nil {
			return "", err
		}
	}
	stage.mu.Lock()
	if !stage.chat.locked || stage.exited {
		stage.mu.Unlock()
		return "", protocol.Reject("agent-no-lockdown", "the requested session is unavailable")
	}
	err = s.sendChatTurn(ctx, conn, stage, conversation, firstChannelText(turn.Text, "请看图片。"), turn.ID, turn.Images...)
	stage.mu.Unlock()
	if err != nil {
		return "", err
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		stage.mu.Lock()
		item := stage.chat.items["turn:"+turn.ID]
		status, _ := item["state"].(string)
		failure, _ := item["error"].(*string)
		answer := ""
		for i := len(stage.chat.messages) - 1; i >= 0; i-- {
			item := stage.chat.messages[i]
			if item.key == "chat:"+turn.ID+":assistant" {
				answer = item.text
				break
			}
		}
		exited := stage.exited
		stage.mu.Unlock()
		if status == "completed" {
			return answer, nil
		}
		if exited || status != "" {
			if failure != nil && *failure != "" {
				return "", errors.New(*failure)
			}
			return "", errors.New("the agent stopped before answering")
		}
		select {
		case <-ctx.Done():
			interrupt, cancel := context.WithTimeout(c.server.ctx, 3*time.Second)
			stage.mu.Lock()
			_ = s.interruptChat(interrupt, conn, stage)
			stage.mu.Unlock()
			cancel()
			return "", ctx.Err()
		case <-ticker.C:
		case <-stage.done:
		}
	}
}

func (c *channelService) finishFailure(ctx context.Context, turn store.ChannelTurn, channel store.SavedChannel, err error) error {
	say, state := "现在答不了，请稍后再试。", "failed"
	if errors.Is(err, context.DeadlineExceeded) {
		say, state = "这个问题查太久了，换个更具体的问法试试。", "timeout"
	}
	var reason *string
	var rejected *protocol.RPCError
	if errors.As(err, &rejected) && rejected.Data != nil {
		reason = optionalText(rejected.Data.Reason)
	}
	detail, _ := channels.Redact(err.Error(), []string{c.server.token})
	return c.server.db.FinishChannelTurn(ctx, turn, store.ChannelTurnResult{
		State: state, Detail: optionalText(protocol.ClipText(detail, 4000)), Reason: reason,
		Messages: []string{channels.FormatNotice(channel.Platform, say)},
	})
}

type channelDaemonStatus struct {
	Daemon string `json:"daemon"`
	PID    *int   `json:"pid"`
}

func (s *Server) channelReadiness(ctx context.Context) channelDaemonStatus {
	unknown := channelDaemonStatus{Daemon: "unavailable"}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	conn, err := daemon.Dial(ctx, s.dataHome)
	if err != nil {
		return unknown
	}
	defer conn.Close()
	var info struct {
		PID      int
		Features []string
	}
	if err := conn.Call(ctx, "info", nil, &info); err != nil || info.PID <= 0 {
		return unknown
	}
	if slices.Contains(info.Features, "clean-pipe") {
		return channelDaemonStatus{Daemon: "ready", PID: &info.PID}
	}
	err = conn.Call(ctx, "spawnPipeClean", json.RawMessage("null"), nil)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unknown-method") {
			return channelDaemonStatus{Daemon: "outdated", PID: &info.PID}
		}
		if ctx.Err() == nil {
			return channelDaemonStatus{Daemon: "ready", PID: &info.PID}
		}
	}
	return unknown
}

func firstChannelText(text, fallback string) string {
	if strings.TrimSpace(text) != "" {
		return text
	}
	return fallback
}

func (s *Server) deleteChannelConversation(ctx context.Context, id string) error {
	conversation, err := s.db.Conversation(ctx, id)
	if err != nil {
		return err
	}
	if string(conversation.Channel) == "null" {
		return protocol.Reject("channel-managed", "the conversation is outside channel scope")
	}
	if config := s.channels.Load(); config != nil {
		config.mu.Lock()
		if cancel := config.turns[id]; cancel != nil {
			cancel()
		}
		config.mu.Unlock()
	}
	if conversation.SessionID != nil {
		conn, err := s.readyDaemon(ctx)
		if err != nil {
			return err
		}
		if active, found := s.chatSessions.Load(*conversation.SessionID); found {
			if _, err := s.stopChat(ctx, conn, active.(*chatSession)); err != nil {
				return err
			}
		}
	}
	if err := s.db.DeleteChannelConversation(ctx, id); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(s.dataHome, "sessions", id))
}
