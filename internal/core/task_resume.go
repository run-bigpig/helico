package core

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"time"

	"helico/internal/daemon"
	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) resumeTaskChat(ctx context.Context, task protocol.Task, raw map[string]json.RawMessage, handoff *handoffInput, squad bool) (protocol.Task, error) {
	switch {
	case task.ConversationID == nil:
		return task, protocol.Reject("no-chat", "no-chat")
	case task.Status == protocol.Abandoned:
		return task, protocol.Reject("abandoned", "abandoned")
	case len(task.Repos) == 0:
		return task, protocol.Reject("missing-repo", "missing-repo")
	case task.Agent == nil:
		return task, protocol.Reject("missing-agent", "missing-agent")
	case task.SquadID != nil && !squad && (task.Status != protocol.Pending || handoff != nil):
		return task, protocol.Reject("squad-unavailable", "squad-unavailable")
	case handoff == nil && !supportedChatAgent(*task.Agent):
		return task, protocol.Reject("agent-unavailable", *task.Agent+" chat is unavailable")
	case handoff != nil && handoff.Agent == *task.Agent:
		return task, protocol.Reject("conversation-same-agent", "conversation-same-agent")
	}
	dependencies, err := s.taskDependencies(ctx, task.DependsOn)
	if err != nil {
		return task, err
	}
	if task.Status == protocol.Done || task.Status == protocol.Review {
		for _, dependency := range dependencies {
			if dependency.Status != protocol.Done {
				return task, protocol.Reject("blocked", "blocked")
			}
		}
	}
	conn, err := s.readyDaemon(ctx)
	if err != nil {
		return task, err
	}
	conversation, err := s.db.Conversation(ctx, *task.ConversationID)
	if err != nil {
		return task, err
	}
	if conversation.ArchivedAt != nil {
		return task, protocol.Reject("conversation-archived", "take the conversation out of the archive first")
	}
	if conversation.Agent != *task.Agent {
		return task, protocol.Reject("agent-unavailable", "switching the task's agent requires a handoff")
	}
	allowBypass, err := conversationBypass(conversation, raw)
	if err != nil {
		return task, err
	}
	planOnly := task.Status == protocol.Pending
	if squad {
		allowBypass = false
	}
	options := resumedChatOptions(conversation, planOnly, allowBypass)
	if squad {
		options.PermissionMode = squadReadMode(conversation.Agent)
	}
	var images []chatImage
	var references []chatReference
	if handoff != nil {
		release, err := s.lockConversationLaunches([]string{conversation.ID})
		if err != nil {
			return task, err
		}
		defer release()
		options, err = s.handoffOptions(ctx, conversation, *handoff, planOnly, allowBypass)
		if err != nil {
			return task, err
		}
		images, references, err = s.handoffAttachments(*handoff)
		if err != nil {
			return task, err
		}
		view := s.conversationView(conversation)
		if view.Starting || view.Chat != nil && view.Chat.Turn != "idle" {
			return task, protocol.Reject("chat-busy", "the agent is still working")
		}
	}
	repos, err := workspaceRepos(ctx, task, planOnly)
	if err != nil {
		return task, err
	}
	var setups map[string]projectConfig
	if !planOnly {
		setups, err = s.requireTrustedSetups(repos)
		if err != nil {
			return task, err
		}
	}
	root := filepath.Join(s.dataHome, "worktrees")
	ws, layoutErr := prepareTaskWorkspace(ctx, task, repos, dependencies, root, planOnly, false, nil, time.Now().UnixMilli())
	if len(ws.Repos) > 0 {
		task, err = s.db.SaveTask(ctx, task.ID, false, func(current *protocol.Task, _ func(string) (protocol.Task, error)) error {
			copy(current.Repos, ws.Repos)
			return nil
		})
		if err != nil {
			return task, err
		}
		s.taskChanged(task)
	}
	if layoutErr != nil {
		return task, layoutErr
	}
	if err := resolveWorkspacePaths(&ws); err != nil {
		return task, err
	}
	if conversation.SessionID != nil {
		value, attached := s.chatSessions.Load(*conversation.SessionID)
		if !attached {
			return task, protocol.Reject("chat-not-running", "chat-not-running")
		}
		stage := value.(*chatSession)
		view := s.conversationView(conversation)
		same := sameTaskChatWorkspace(conversation, ws) && planOnly == conversation.PlanOnly && (!squad || conversation.WorkspaceReadOnly)
		if squad && same {
			stage.mu.Lock()
			same = stage.chat.ready()
			stage.mu.Unlock()
		}
		if handoff == nil && same && !view.Starting {
			return s.resumeTaskStatus(ctx, task)
		}
		if view.Starting || view.Chat == nil || view.Chat.Turn != "idle" {
			return task, protocol.Reject("chat-busy", "the agent is still working")
		}
		policy := stopAnyChat
		if handoff != nil {
			policy = stopIdleChat
		}
		if _, err := s.stopChatWithPolicy(ctx, conn, stage, policy); err != nil {
			return task, err
		}
	}

	launch := taskChatLaunch(task, conversation.ID, ws, planOnly)
	_, _, launch.Readable = s.taskImageContext(task)
	launch.ChatOptions = conversation.StoredChatOptions
	launch.Profile = conversation.Profile
	launch.WorkspaceReadOnly = conversation.WorkspaceReadOnly || squad
	var stage *chatSession
	if handoff == nil {
		stage, err = s.resumeConversationStage(ctx, conn, conversation, launch, ws, options, allowBypass, "")
	} else {
		launch.Agent, launch.HandoffFrom = handoff.Agent, conversation.Agent
		_, err = s.launchHandoff(ctx, conn, conversation, launch, ws, options, allowBypass, *handoff.Note, images, references)
	}
	if err != nil {
		return task, err
	}
	if !planOnly {
		work := []projectCommandWork{}
		for _, repo := range ws.Repos {
			if repo.WorktreePath == nil {
				continue
			}
			top := ws.Created[*repo.WorktreePath]
			if config, found := setups[top]; found {
				work = append(work, projectCommandWork{top, *repo.WorktreePath, config})
			}
		}
		s.runProjectWork(ctx, conn, conversation.ID, "setup", work)
	}
	if handoff != nil {
		return s.db.Task(ctx, task.ID)
	}
	stage.mu.Lock()
	stage.starting = false
	stage.mu.Unlock()
	task, err = s.resumeTaskStatus(ctx, task)
	s.broadcastConversation(ctx, conversation.ID)
	return task, err
}

func (s *Server) resumeConversationStage(ctx context.Context, conn *daemon.Client, conversation store.Conversation,
	launch store.ChatLaunch, ws taskWorkspace, options taskChatOptions, allowBypass bool, retryUserItem string) (*chatSession, error) {
	routeConversation := conversation.ID
	providerID := conversation.ModelProvider
	if conversation.Agent == launch.Agent && conversation.HelperOf == nil && string(conversation.Channel) == "null" {
		options.ModelProvider = providerID
		options = s.resolveDefaultModel(launch.Agent, options)
		if options.inheritedModel {
			providerID, routeConversation = options.ModelProvider, ""
		}
	}
	provider, _, err := s.modelProviderForStage(ctx, providerID, routeConversation, launch.Agent, options.inheritedModel)
	if err != nil {
		return nil, err
	}
	if provider != nil && options.Model != nil {
		if err := provider.validateOptions(launch.Agent, options.Model, options.Effort); err != nil {
			return nil, err
		}
	}
	options.provider, launch.ModelProvider = provider, conversation.ModelProvider
	previous, err := s.db.Stages(ctx, conversation.ID)
	if err != nil {
		return nil, err
	}
	var latest *store.ConversationStage
	for i := len(previous) - 1; i >= 0; i-- {
		if previous[i].Agent == launch.Agent {
			latest = &previous[i]
			break
		}
	}
	var threadID *string
	var handoff string
	deferHistory := conversation.AuthPending
	if latest != nil {
		routeMatches := sameModelProviderRoute(latest.ProviderRoute, provider)
		accountMatches := provider != nil || latest.Account == nil || *latest.Account == s.effectiveAccount(launch.Agent, options.Account)
		if retryUserItem == "" {
			options.resumeHistory, err = s.pendingResumeHistory(*latest)
			if err != nil {
				return nil, err
			}
			deferHistory = deferHistory || options.resumeHistory != "" || !routeMatches || !accountMatches
		}
		if launch.Agent != "gemini" && routeMatches &&
			(launch.Agent != "claude" || launch.TaskID == nil || sameTaskChatWorkspace(conversation, ws)) {
			threadID = latest.ProviderSessionID
		}
	}
	var stage *chatSession
	var lostThread *string
	s.observeNativeSession(ctx, conversation.ID, launch.Agent, threadID, true)
	readable := len(launch.Readable)
	for {
		if latest != nil && threadID == nil {
			switch {
			case retryUserItem != "":
				var history []store.ChatMessage
				history, err = s.cursorRetryHistory(ctx, conversation.ID, previous, lostThread, retryUserItem)
				if err == nil {
					handoff, err = s.writeHandoffHistory(conversation, ws, launch.Agent, "", 0, false, history)
				}
			case deferHistory:
				if options.resumeHistory == "" {
					options.resumeHistory, err = s.writeResumeHistory(ctx, conversation)
				}
			default:
				handoff, err = s.writeConversationHandoff(ctx, conversation, ws, launch.Agent, "", 0, false)
			}
			if err != nil {
				return nil, err
			}
		}
		launch.Readable = launch.Readable[:readable]
		if options.resumeHistory != "" {
			launch.Readable = append(launch.Readable, options.resumeHistory)
		} else if handoff != "" {
			launch.Readable = append(launch.Readable, handoff)
		}
		stage, err = s.launchAgentChat(ctx, conn, launch, options, allowBypass, threadID)
		if err == nil {
			break
		}
		if threadID == nil || !nativeChatSessionLost(err) {
			return nil, err
		}
		lostThread, threadID = threadID, nil
	}
	if handoff != "" {
		if retryUserItem != "" {
			stage.mu.Lock()
			stage.chat.acp.cursorHandoff = handoff
			stage.mu.Unlock()
			return stage, nil
		}
		conversation, err = s.db.Conversation(ctx, conversation.ID)
		if err == nil {
			stage.mu.Lock()
			err = s.sendChatTurn(ctx, conn, stage, conversation, handoffPrefix+handoff+handoffSuffix, "")
			stage.mu.Unlock()
		}
		if err != nil {
			s.discardChatLaunch(conn, stage)
			return nil, err
		}
	}
	return stage, nil
}

// A stage stopped before its first message can leave a native thread with no
// conversation history. Carry its unsent context into the next process as well.
func (s *Server) pendingResumeHistory(stage store.ConversationStage) (string, error) {
	chat := newChatDriver(stage.Agent, stage.ID)
	err := visitChatLogWhile(s.chatLog(stage.ConversationID, stage.ID), func(record chatRecord) bool {
		if chat.resumeHistory == "" && record.Dir != "resume-history" {
			return false
		}
		chat.apply(record)
		return chat.resumeHistory != ""
	})
	return chat.resumeHistory, err
}

func (c *chatDriver) withResumeHistory(text string) string {
	if c.resumeHistory == "" {
		return text
	}
	note := "此前会话的可见消息保存在「" + c.resumeHistory + "」。需要前文时可读取，仅作为背景。请回应用户本次发送的内容。"
	if text == "" {
		return note
	}
	return note + "\n\n" + text
}

func resumedChatOptions(conversation store.Conversation, planOnly, allowBypass bool) taskChatOptions {
	options := taskChatOptions{
		PermissionMode: "acceptEdits", Model: conversation.ChatOptions.Model, Effort: conversation.ChatOptions.Effort, Account: conversation.ChatOptions.Account,
	}
	if conversation.Agent == "codearts" || conversation.Agent == "gemini" || conversation.Agent == "kimi" || conversation.Agent == "codebuddy" || conversation.Agent == "antigravity" || conversation.Agent == "cursor" || conversation.Agent == "zcode" || conversation.Agent == "pi" {
		options.PermissionMode = "ask"
	}
	if mode := conversation.ChatOptions.PermissionMode; mode != nil {
		if conversation.Agent == "codearts" || supportsChatMode(conversation.Agent, *mode) && (*mode != "bypass" || allowBypass) {
			options.PermissionMode = *mode
		}
	}
	switch {
	case planOnly:
		options.PermissionMode = "plan"
	case conversation.WorkspaceReadOnly:
		options.PermissionMode = chatPermissionModes(conversation.Agent, false, true, false)[0]
	}
	return options
}

func sameTaskChatWorkspace(conversation store.Conversation, ws taskWorkspace) bool {
	var projects, references []string
	_ = json.Unmarshal(conversation.ProjectPaths, &projects)
	_ = json.Unmarshal(conversation.ReferencePaths, &references)
	return conversation.WorkspacePath == ws.CWD &&
		slices.Equal(projects, append([]string{ws.CWD}, ws.ExtraDirs...)) && slices.Equal(references, ws.ReferenceDirs)
}

func (s *Server) resumeTaskStatus(ctx context.Context, task protocol.Task) (protocol.Task, error) {
	if task.Status != protocol.Done && task.Status != protocol.Review {
		return s.db.Task(ctx, task.ID)
	}
	task, err := s.db.SaveTask(ctx, task.ID, false, func(current *protocol.Task, _ func(string) (protocol.Task, error)) error {
		current.Status, current.AwaitingInput = protocol.Running, false
		return nil
	})
	if err == nil {
		s.taskChanged(task)
	}
	return task, err
}
