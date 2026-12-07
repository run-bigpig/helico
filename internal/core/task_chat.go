package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"helico/internal/agents/codex"
	"helico/internal/agents/jsonrpc"
	"helico/internal/daemon"
	"helico/internal/fileops"
	"helico/internal/git"
	"helico/internal/protocol"
	"helico/internal/store"
)

type codexMode struct {
	approval string
	sandbox  string
	policy   string
	network  bool
}

var codexModes = map[string]codexMode{
	"plan":        {"on-request", "read-only", "readOnly", false},
	"readOnly":    {"on-request", "read-only", "readOnly", false},
	"ask":         {"untrusted", "workspace-write", "workspaceWrite", false},
	"acceptEdits": {"on-request", "workspace-write", "workspaceWrite", true},
	"bypass":      {"never", "danger-full-access", "dangerFullAccess", true},
}

func codexPermissionModes(planOnly, readOnly, allowBypass bool) []string {
	if readOnly {
		return []string{"readOnly"}
	}
	if planOnly {
		return []string{"plan"}
	}
	modes := []string{"ask", "acceptEdits", "plan", "readOnly"}
	if allowBypass {
		modes = append(modes, "bypass")
	}
	return modes
}

type taskChatOptions struct {
	PermissionMode string  `json:"permissionMode"`
	Model          *string `json:"model,omitempty"`
	Effort         *string `json:"effort,omitempty"`
	ModelProvider  *string `json:"modelProvider,omitempty"`
	Account        *string `json:"account,omitempty"`
	provider       *modelProviderLaunch
	inheritedModel bool
	resumeHistory  string
	knowledge      *knowledgeBase
	skills         string
	fork           *nativeChatFork
}

var taskPermissionModes = []string{"ask", "acceptEdits", "plan", "auto", "readOnly", "bypass"}

// The wire patch retains explicit nulls so they can reset an earlier choice.
func taskLaunchPatch(fields map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	patch := make(map[string]json.RawMessage, 4)
	if raw, ok := fields["permissionMode"]; ok {
		var mode string
		if json.Unmarshal(raw, &mode) != nil || !slices.Contains(taskPermissionModes, mode) {
			return nil, invalid("invalid task permission mode")
		}
		patch["permissionMode"] = raw
	}
	for _, key := range []string{"model", "effort", "modelProvider"} {
		raw, found := fields[key]
		if !found {
			continue
		}
		var value *string
		if json.Unmarshal(raw, &value) != nil {
			return nil, invalid(key + " must be a string or null")
		}
		if value != nil {
			if key == "modelProvider" {
				if !catalogProviderID.MatchString(*value) {
					return nil, invalid("invalid model provider id")
				}
			} else {
				*value = strings.Trim(*value, taskTextWhitespace)
				if *value == "" || utf8.RuneCountInString(*value) > 200 {
					return nil, invalid(key + " must contain 1–200 characters")
				}
			}
		}
		patch[key] = encodeJSON(value)
	}
	return patch, nil
}

func configuredTaskChat(task protocol.Task, raw map[string]json.RawMessage) (taskChatOptions, bool, error) {
	fields, err := object(task.Launch)
	if err != nil {
		return taskChatOptions{}, false, err
	}
	allowBypass := false
	if allow, sent := raw["allowBypass"]; sent && (string(allow) == "null" || json.Unmarshal(allow, &allowBypass) != nil) {
		return taskChatOptions{}, false, invalid("allowBypass must be a boolean")
	}
	patch, err := taskLaunchPatch(raw)
	if err != nil {
		return taskChatOptions{}, false, err
	}
	maps.Copy(fields, patch)
	launch := taskChatOptions{PermissionMode: "plan"}
	if *task.Agent == "codearts" || *task.Agent == "gemini" || *task.Agent == "kimi" || *task.Agent == "codebuddy" || *task.Agent == "antigravity" || *task.Agent == "cursor" || *task.Agent == "zcode" || *task.Agent == "pi" {
		launch.PermissionMode = "ask"
	}
	if json.Unmarshal(encodeJSON(fields), &launch) != nil || string(fields["permissionMode"]) == "null" {
		return launch, false, invalid("invalid task launch options")
	}
	for _, value := range []*string{launch.Model, launch.Effort} {
		if value != nil {
			*value = strings.Trim(*value, taskTextWhitespace)
			if *value == "" || utf8.RuneCountInString(*value) > 200 {
				return launch, false, invalid("model and effort must contain 1–200 characters")
			}
		}
	}
	if !supportsChatMode(*task.Agent, launch.PermissionMode) {
		return launch, false, protocol.Reject("chat-option-invalid", *task.Agent+" does not support "+launch.PermissionMode)
	}
	if launch.PermissionMode == "bypass" && !allowBypass {
		return launch, false, protocol.Reject("chat-option-invalid", "全部放行需要先在设置中开启")
	}
	if launch.ModelProvider != nil && !catalogProviderID.MatchString(*launch.ModelProvider) {
		return launch, false, invalid("invalid model provider id")
	}
	return launch, allowBypass, nil
}

func taskLaunchRecord(previous json.RawMessage, raw map[string]json.RawMessage, options taskChatOptions) json.RawMessage {
	stored, _ := object(previous)
	fields := map[string]any{"permissionMode": options.PermissionMode}
	for key, value := range map[string]*string{"model": options.Model, "effort": options.Effort, "modelProvider": options.ModelProvider} {
		if value != nil || stored[key] != nil || raw[key] != nil {
			fields[key] = value
		}
	}
	if options.Account != nil {
		fields["account"] = options.Account
	}
	return encodeJSON(fields)
}

func (s *Server) startTaskChat(ctx context.Context, task protocol.Task, raw map[string]json.RawMessage, unattended bool, squad *squadTaskLaunch) (protocol.Task, error) {
	switch {
	case task.Status != protocol.Pending:
		return task, protocol.Reject("not-pending", "not-pending")
	case len(task.Repos) == 0:
		return task, protocol.Reject("missing-repo", "missing-repo")
	case task.Agent == nil:
		return task, protocol.Reject("missing-agent", "missing-agent")
	case task.SquadID != nil && squad == nil:
		return task, protocol.Reject("squad-unavailable", "squad-unavailable")
	case !supportedChatAgent(*task.Agent):
		return task, protocol.Reject("agent-unavailable", *task.Agent+" chat is unavailable")
	}
	dependencies, err := s.taskDependencies(ctx, task.DependsOn)
	if err != nil {
		return task, err
	}
	planOnly := unfinishedScheduleDependencies(dependencies)
	if unattended && planOnly {
		return task, protocol.Reject("dependencies-unfinished", "dependencies-unfinished")
	}
	if squad != nil {
		planOnly = squad.planning
	}
	if planOnly && squad == nil && task.ConversationID != nil {
		attempt := lastTaskAttempt(task)
		if attempt == nil {
			return task, protocol.Reject("planning", "planning")
		}
		stages, err := s.db.Stages(ctx, *task.ConversationID)
		if err != nil {
			return task, err
		}
		if len(stages) > 0 {
			last := stages[len(stages)-1]
			if last.EndedAt == nil || *last.EndedAt > attempt.At {
				return task, protocol.Reject("planning", "planning")
			}
		}
	}
	var options taskChatOptions
	var allowBypass bool
	if squad == nil {
		options, allowBypass, err = configuredTaskChat(task, raw)
		if err != nil {
			return task, err
		}
	} else {
		options = squad.options
	}
	if planOnly && options.PermissionMode != "plan" {
		return task, protocol.Reject("dependencies-unfinished", "dependencies-unfinished")
	}
	repos, err := workspaceRepos(ctx, task, planOnly)
	if err != nil {
		return task, err
	}
	var gitDirs []string
	for _, repo := range repos {
		gitDirs = append(gitDirs, repo.Path)
		if repo.WorktreePath != nil {
			gitDirs = append(gitDirs, *repo.WorktreePath)
		}
	}
	releaseGit, err := s.admitGitAgent(ctx, gitDirs...)
	if err != nil {
		return task, err
	}
	defer releaseGit()
	var setups map[string]projectConfig
	if !planOnly {
		setups, err = s.requireTrustedSetups(repos)
		if err != nil {
			return task, err
		}
	}
	conn, err := s.sessionDaemon(ctx)
	if err != nil {
		return task, err
	}
	if err := s.recoverChats(ctx, conn); err != nil {
		return task, err
	}
	conversationID := uuid.NewString()
	if squad != nil {
		conversationID = squad.conversationID
	}
	var planningStage *chatSession
	var existing store.Conversation
	if task.ConversationID != nil {
		conversationID = *task.ConversationID
		existing, err = s.db.Conversation(ctx, conversationID)
		if err != nil {
			return task, err
		}
		if _, received := raw["modelProvider"]; (received || squad != nil && options.ModelProvider != nil) && !sameText(options.ModelProvider, existing.ModelProvider) {
			return task, protocol.Reject("model-provider-fixed", "任务的服务商在第一次启动时已定下")
		}
		options.ModelProvider = existing.ModelProvider
		if existing.AuthenticationAgent == *task.Agent {
			options.Account = existing.ChatOptions.Account
			if _, sent := raw["model"]; !sent {
				options.Model = existing.ChatOptions.Model
			}
			if _, sent := raw["effort"]; !sent {
				options.Effort = existing.ChatOptions.Effort
			}
		}
		if existing.SessionID != nil {
			value, attached := s.chatSessions.Load(*existing.SessionID)
			activity := s.conversationView(existing).Chat
			if !existing.PlanOnly || !attached || activity == nil || activity.Turn != "idle" {
				return task, protocol.Reject("chat-busy", "the agent is still working")
			}
			planningStage = value.(*chatSession)
		}
	}
	savedOptions := options
	options = s.resolveDefaultModel(*task.Agent, options)
	routeConversation := conversationID
	if options.inheritedModel {
		routeConversation = ""
	}
	provider, _, err := s.modelProviderForStage(ctx, options.ModelProvider, routeConversation, *task.Agent, task.ConversationID == nil || options.inheritedModel)
	if err != nil {
		return task, err
	}
	if provider != nil {
		if err := provider.validateOptions(*task.Agent, options.Model, options.Effort); err != nil {
			return task, err
		}
		options.provider = provider
	} else if options.Model != nil || options.Effort != nil {
		catalog, err := s.chatCatalogCall(ctx, encodeJSON(map[string]string{"agent": *task.Agent}))
		if err != nil {
			return task, err
		}
		var models []chatModel
		if catalog != nil {
			models = catalog.Models
		}
		state := chatItem{"models": models}
		var model string
		if options.Model != nil {
			model = *options.Model
			if err := validateChatOption(state, model, "model", model, false); err != nil {
				return task, err
			}
		} else if index := slices.IndexFunc(models, func(model chatModel) bool { return model.IsDefault }); index >= 0 {
			model = models[index].ID
		}
		if options.Effort != nil {
			if err := validateChatOption(state, model, "effort", *options.Effort, false); err != nil {
				return task, err
			}
		}
	}
	root := filepath.Join(s.dataHome, "worktrees")
	var pinned map[string]string
	if squad != nil {
		pinned = squad.pinned
	}
	ws, layoutErr := prepareTaskWorkspace(ctx, task, repos, dependencies, root, planOnly, true, pinned, time.Now().UnixMilli())
	if layoutErr == nil || len(ws.Repos) > 0 {
		// Preserve successfully created worktrees if checkout of a later repository fails.
		saveCtx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
		task, err = s.db.SaveTask(saveCtx, task.ID, false, func(current *protocol.Task, resolve func(string) (protocol.Task, error)) error {
			if unattended {
				if err := checkTaskSchedule(*current); err != nil {
					return err
				}
				for _, id := range current.DependsOn {
					dependency, err := resolve(id)
					if err != nil {
						return err
					}
					if dependency.Status != protocol.Done {
						return protocol.Reject("dependencies-unfinished", "dependencies-unfinished")
					}
				}
			} else if squad == nil {
				current.Launch = taskLaunchRecord(current.Launch, raw, savedOptions)
			}
			copy(current.Repos, ws.Repos)
			return nil
		})
		cancel()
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
	if planningStage != nil {
		if _, err := s.stopChat(ctx, conn, planningStage); err != nil {
			return task, err
		}
	}
	launch := taskChatLaunch(task, conversationID, ws, planOnly)
	_, _, launch.Readable = s.taskImageContext(task)
	launch.ModelProvider = savedOptions.ModelProvider
	if existing.AuthenticationAgent != "" {
		launch.ChatOptions = existing.StoredChatOptions
	}
	if squad != nil {
		launch.WorkspaceReadOnly = !planOnly
		if squad.profile != nil {
			launch.Profile = encodeJSON(squad.profile)
		}
	}
	var stage *chatSession
	if squad != nil && squad.resume {
		stage, err = s.resumeConversationStage(ctx, conn, existing, launch, ws, options, false, "")
	} else {
		stage, err = s.launchAgentChat(ctx, conn, launch, options, allowBypass, nil)
	}
	if err != nil {
		return task, err
	}
	if !planOnly {
		removePlanningCheckouts(ctx, root, task.ID)
	}
	conversation, err := s.db.Conversation(ctx, conversationID)
	if err != nil {
		return task, err
	}
	var team *squadRecord
	if squad != nil {
		team = &squad.squad
	}
	prompt := taskChatPrompt(task, ws, dependencies, planOnly, options.PermissionMode, s.previousTaskAttempt(ctx, task), team)
	if squad != nil && squad.brief != "" && !planOnly {
		prompt += "\n\n" + squad.brief
	}
	if !planOnly {
		task, err = s.db.SaveTask(ctx, task.ID, false, func(current *protocol.Task, _ func(string) (protocol.Task, error)) error {
			current.Status, current.AwaitingInput = protocol.Running, false
			return nil
		})
		if err != nil {
			s.killTaskChat(conn, stage.sessionID)
			return task, err
		}
		s.taskChanged(task)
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
		failures := s.runProjectWork(ctx, conn, conversationID, "setup", work)
		prompt = appendProjectNote(prompt, setups, failures, repos)
	}
	if unattended {
		prompt += "\n\n" + scheduledUnattendedNote
	}
	imageNote, images, _ := s.taskImageContext(task)
	if imageNote != "" {
		prompt += "\n\n" + imageNote
	}
	prompt, sourceImages, sourceDelivery := s.includeTaskSource(ctx, task, conversation.ID, prompt)
	for _, image := range sourceImages {
		if len(images) == 10 {
			break
		}
		if !slices.Contains(images, image) {
			images = append(images, image)
		}
	}
	ref := ""
	if sourceDelivery != nil {
		ref = sourceDelivery.Ref
	}
	stage.mu.Lock()
	err = s.sendChatTurn(ctx, conn, stage, conversation, prompt, ref, images...)
	stage.starting = false
	stage.mu.Unlock()
	if sourceDelivery != nil {
		if saveErr := s.sourceUpdates.FinishInitial(ctx, *sourceDelivery, err); saveErr != nil && ctx.Err() == nil {
			log.Printf("Record initial source delivery: %v", saveErr)
		}
	}
	s.broadcastConversation(ctx, conversationID)
	if err != nil {
		s.killTaskChat(conn, stage.sessionID)
		return task, err
	}
	task, err = s.db.Task(ctx, task.ID)
	if err == nil {
		s.taskChanged(task)
	}
	return task, err
}

func taskChatLaunch(task protocol.Task, conversationID string, ws taskWorkspace, planOnly bool) store.ChatLaunch {
	return store.ChatLaunch{
		ConversationID: conversationID, TaskID: &task.ID, Agent: *task.Agent,
		Title: task.Title, TitleLocked: true, CWD: ws.CWD, Projects: append([]string{ws.CWD}, ws.ExtraDirs...),
		References: ws.ReferenceDirs, PlanOnly: planOnly,
	}
}

func storedChatOptions(agentKind string, previous json.RawMessage, options taskChatOptions, allowBypass bool) json.RawMessage {
	fields, err := object(previous)
	if err != nil {
		fields = make(map[string]json.RawMessage)
	}
	agent, err := object(fields[agentKind])
	if err != nil {
		agent = make(map[string]json.RawMessage)
	}
	if !options.inheritedModel {
		agent["model"], agent["effort"] = encodeJSON(options.Model), encodeJSON(options.Effort)
	}
	if options.Account != nil {
		agent["account"] = encodeJSON(options.Account)
	}
	fields["permissionMode"], fields["allowBypass"] = encodeJSON(options.PermissionMode), encodeJSON(allowBypass)
	fields[agentKind] = encodeJSON(agent)
	return encodeJSON(fields)
}

func appendProjectNote(prompt string, setups map[string]projectConfig, failures []string, repos []workspaceRepo) string {
	checks := []string{}
	seen := map[string]bool{}
	for _, repo := range repos {
		if check := setups[repo.top].Check; check != nil && !seen[*check] {
			checks = append(checks, "`"+*check+"`")
			seen[*check] = true
		}
	}
	if len(checks) > 0 {
		prompt += "\n\n提交验收时 helico 会运行项目配置的检查：" + strings.Join(checks, "、") + "，没通过就退回给你修复。交付前先自己运行一遍。"
	}
	for _, failure := range failures {
		prompt += "\n\n工作区准备（项目配置的 setup）没有成功，需要的话先处理：" + failure
	}
	return prompt
}

func (s *Server) killTaskChat(conn *daemon.Client, sessionID string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), 5*time.Second)
	defer cancel()
	_ = conn.Call(ctx, "kill", map[string]any{"sessionId": sessionID, "force": true}, nil)
}

func resolveWorkspacePaths(ws *taskWorkspace) error {
	paths := []*string{&ws.CWD}
	for _, dirs := range [][]string{ws.ExtraDirs, ws.ReferenceDirs} {
		for index := range dirs {
			paths = append(paths, &dirs[index])
		}
	}
	for _, path := range paths {
		resolved, err := filepath.EvalSymlinks(*path)
		if err != nil {
			return err
		}
		*path = resolved
	}
	return nil
}

func (s *Server) initializeTaskCodex(ctx context.Context, conn *daemon.Client, stage *chatSession, cwd string,
	options taskChatOptions, resume *string, profileRaw json.RawMessage, channelInstructions string, servers []codex.MCPServer) error {
	_, err := s.callCodex(ctx, conn, stage, codex.Initialize())
	if err != nil {
		return err
	}
	mode := codexModes[options.PermissionMode]
	stage.mu.Lock()
	err = s.sendCodex(ctx, conn, stage, jsonrpc.Request("", "initialized", nil), "")
	stage.mu.Unlock()
	if err != nil {
		return err
	}
	thread := codex.ThreadOptions{
		CWD: cwd, ApprovalPolicy: mode.approval, Sandbox: mode.sandbox, Model: options.Model,
		Resume: resume, ChannelInstructions: channelInstructions,
	}
	if len(servers) != 0 {
		config, err := s.callCodex(ctx, conn, stage, jsonrpc.Request("helico-config", "config/read", map[string]string{"cwd": cwd}))
		if err != nil {
			return err
		}
		thread.Config = codex.MCPConfig(codex.SummarizeConfig(config.Result).Config.MCPServers, servers)
	}
	if options.fork != nil {
		thread.FromTurn = &options.fork.at
	}
	if channelInstructions == "" {
		if profile, err := readAgentProfile(profileRaw); err == nil && profile.Name != "" {
			thread.Instructions = append(thread.Instructions, "你是用户配置的智能体「"+profile.Name+"」。\n"+profile.Instructions)
		}
		if options.knowledge != nil {
			thread.Instructions = append(thread.Instructions, options.knowledge.note())
		}
	}
	if reply, err := s.callCodex(ctx, conn, stage, codex.ThreadRequest("helico-thread", thread)); err != nil {
		if resume != nil && reply.Error != nil && (reply.Error.Message == "no rollout found for thread id "+*resume ||
			options.fork != nil && reply.Error.Code == -32601) {
			return errNativeChatSessionMissing
		}
		return err
	}
	s.loadStageCodexCatalog(ctx, conn, stage, len(servers) == 0)
	stage.mu.Lock()
	defer stage.mu.Unlock()
	if stage.exited || stage.chat.threadID == "" || resume != nil && (stage.chat.threadID == *resume) == (options.fork != nil) {
		return errors.New("Codex did not open a thread")
	}
	stage.chat.permission = options.PermissionMode
	if stage.chat.effort == "" && options.Effort != nil {
		stage.chat.effort = *options.Effort
	}
	now := time.Now().UnixMilli()
	record := chatRecord{Dir: "item", At: now, Item: stage.chat.optionsState(now), Effort: stage.chat.effort}
	if err := appendChatRecords(stage.logPath, []chatRecord{record}); err != nil {
		return err
	}
	return s.applyChatRecords(ctx, stage, []chatRecord{record})
}

func (s *Server) sendChatTurn(ctx context.Context, conn *daemon.Client, stage *chatSession, conversation store.Conversation, text, ref string, images ...string) error {
	return s.sendReferencedTurn(ctx, conn, stage, conversation, text, ref, nil, images...)
}

func (s *Server) sendReferencedTurn(ctx context.Context, conn *daemon.Client, stage *chatSession, conversation store.Conversation,
	text, ref string, references []json.RawMessage, images ...string) error {
	permission := stage.chat.permission
	if permission == "" {
		permission = "plan"
		if conversation.ChatOptions.PermissionMode != nil {
			permission = *conversation.ChatOptions.PermissionMode
		}
	}
	return s.sendChatTurnWithMode(ctx, conn, stage, conversation, text, ref, permission, references, images...)
}

func (s *Server) sendChatTurnWithMode(ctx context.Context, conn *daemon.Client, stage *chatSession, conversation store.Conversation,
	text, ref, permission string, references []json.RawMessage, images ...string) error {
	if !stage.chat.ready() {
		return protocol.Reject("chat-starting", "the agent is still starting")
	}
	if stage.chat.turnRef != "" || stage.optionChanging || len(stage.chat.pendingIDs(false)) != 0 {
		return protocol.Reject("chat-busy", "the agent is still working")
	}
	if stage.chat.claude != nil {
		if ref == "" {
			ref = uuid.NewString()
		}
		return s.sendClaudeMessage(ctx, conn, stage, text, ref, images, references)
	}
	if stage.chat.acp != nil {
		return s.sendACPMessage(ctx, conn, stage, conversation, text, ref, images, references)
	}
	if stage.chat.zcode != nil {
		return s.sendZCodeMessage(ctx, conn, stage, text, ref, images, references)
	}
	if stage.chat.pi != nil {
		if !slices.Contains(stage.chat.offeredModes, permission) || permission != stage.chat.permission && !stage.chat.pi.managedTools {
			return protocol.Reject("chat-option-invalid", "此 Pi 会话不支持该权限模式")
		}
		return s.sendPiMessage(ctx, conn, stage, text, ref, permission, images, references)
	}
	mode, valid := codexModes[permission]
	if !valid || permission == "bypass" && !conversation.AllowBypass {
		return protocol.Reject("chat-option-invalid", "Codex does not support "+permission)
	}
	if conversation.PlanOnly {
		mode, permission = codexModes["plan"], "plan"
	} else if conversation.WorkspaceReadOnly {
		mode, permission = codexModes["readOnly"], "readOnly"
	}
	policy := map[string]any{"type": mode.policy}
	if mode.policy == "workspaceWrite" {
		var projects []string
		if err := json.Unmarshal(conversation.ProjectPaths, &projects); err != nil {
			return err
		}
		writable := []string{}
		if len(projects) > 1 {
			writable = slices.Clone(projects[1:])
		}
		if base := stage.chat.knowledge; base != nil && base.Write && !slices.Contains(writable, base.Path) {
			writable = append(writable, base.Path)
		}
		policy["writableRoots"], policy["networkAccess"] = writable, mode.network
		policy["excludeTmpdirEnvVar"], policy["excludeSlashTmp"] = false, false
	} else if mode.policy == "readOnly" {
		policy["networkAccess"] = false
	}
	input, imageInfo, err := s.codexTurnInput(text, images)
	if err != nil {
		return err
	}
	params := map[string]any{
		"threadId": stage.chat.threadID, "approvalPolicy": mode.approval, "sandboxPolicy": policy,
		"input": input,
	}
	if stage.chat.locked {
		params["approvalPolicy"] = "never"
		params["sandboxPolicy"] = map[string]any{"type": "readOnly", "networkAccess": false}
		params["environments"] = []any{}
	}
	model, effort := stage.chat.model, optionalText(stage.chat.effort)
	if chosen := stage.chat.optionChanges["model"]; chosen != "" {
		model = chosen
		params["model"] = model
	} else if conversation.ChatOptions.Model != nil {
		model = *conversation.ChatOptions.Model
		params["model"] = model
	}
	if chosen := stage.chat.optionChanges["effort"]; chosen != "" {
		effort = optionalText(chosen)
		params["effort"] = effort
	} else if conversation.ChatOptions.Effort != nil {
		effort = conversation.ChatOptions.Effort
		params["effort"] = effort
	}
	if !stage.chat.locked && (permission == "plan" || stage.chat.planning) && model != "" {
		collaboration := "default"
		if permission == "plan" {
			collaboration = "plan"
		}
		params["collaborationMode"] = map[string]any{
			"mode": collaboration, "settings": map[string]any{"model": model, "reasoning_effort": effort, "developer_instructions": nil},
		}
	}
	id := fmt.Sprintf("helico-turn-%d", stage.chat.turns+1)
	frame := jsonrpc.Request(id, "turn/start", params)
	var wire json.RawMessage
	if stage.chat.resumeHistory != "" {
		note := map[string]any{"type": "text", "text": stage.chat.withResumeHistory(""), "text_elements": []any{}}
		params["input"] = append([]map[string]any{note}, input...)
		wire = encodeJSON(jsonrpc.Request(id, "turn/start", params))
	}
	return s.sendChatFrame(ctx, conn, stage, encodeJSON(frame), wire, ref, imageInfo, references)
}

func (s *Server) codexTurnInput(text string, images []string) ([]map[string]any, []chatImage, error) {
	input := make([]map[string]any, 0, len(images)+1)
	if text != "" {
		input = append(input, map[string]any{"type": "text", "text": text, "text_elements": []any{}})
	}
	imageInfo := make([]chatImage, 0, len(images))
	for _, id := range images {
		path, err := s.attachments.StoredPath(id)
		if err != nil {
			return nil, nil, err
		}
		info, err := s.attachments.Stat(id)
		if err != nil {
			return nil, nil, err
		}
		input = append(input, map[string]any{"type": "localImage", "path": path})
		imageInfo = append(imageInfo, chatImage{ID: id, Width: info.Width, Height: info.Height})
	}
	return input, imageInfo, nil
}

func removePlanningCheckouts(ctx context.Context, root, taskID string) {
	path := filepath.Join(root, taskID[:min(len(taskID), 8)], ".planning")
	entries, err := os.ReadDir(path)
	if err != nil {
		return
	}
	for _, entry := range entries {
		checkout := filepath.Join(path, entry.Name())
		if !entry.IsDir() || git.Read(ctx, checkout, "for-each-ref", "--contains", "HEAD", "--count=1", "--format=%(refname)") == "" {
			continue
		}
		if repo := worktreeRepository(ctx, checkout); repo != "" && !fileops.SameDirectory(repo, checkout) {
			_ = worktreeGit(ctx, repo, "worktree", "remove", "--", checkout)
		}
	}
	_ = os.Remove(path)
}

func taskChatPrompt(task protocol.Task, ws taskWorkspace, dependencies []protocol.Task, planOnly bool, permission, previous string, squad *squadRecord) string {
	sections := taskPromptContext(task, ws, dependencies, planOnly, previous)
	if planOnly {
		opening := "这个任务依赖的任务还没完成，现在先一起规划，等它们完成后再执行。这次只读代码、讨论和规划，不要修改任何文件。"
		if squad != nil {
			opening = squadPlanningPrompt(*squad)
		}
		sections = append([]string{opening}, sections...)
	}
	var kept struct{ Markdown string }
	if !planOnly && json.Unmarshal(task.Plan, &kept) == nil && strings.TrimSpace(kept.Markdown) != "" {
		if squad != nil {
			sections = append(sections, "这是用户已经确认的计划，照它分工派活，不要再提交计划：\n<approved-plan>\n"+strings.TrimSpace(kept.Markdown)+"\n</approved-plan>")
		} else {
			sections = append(sections, "依赖的任务完成之前，我们已经定下了下面的计划。先对照现在的代码核对一遍，需要调整的地方说明原因：\n<saved-plan>\n"+strings.TrimSpace(kept.Markdown)+"\n</saved-plan>")
		}
	}
	switch {
	case squad != nil && planOnly:
		sections = append(sections, "请先阅读相关代码，有不清楚的地方先问我。达成一致后，给出目标、实现方案、涉及的文件、验收标准，以及每项工作交给哪位成员。开发和测试串行，只读分析可以并行。等我批准后再派活。")
	case squad != nil:
		sections = append(sections, squadLeaderPrompt(*squad))
	case planOnly:
		sections = append(sections, "请先阅读相关代码，有不清楚的地方先问我。达成一致后，给出完整的实现计划，包括目标、实现方案、涉及的文件和验收标准。")
		if task.Agent != nil && *task.Agent == "dsh" {
			sections = append(sections, "用 exit_plan_mode 提交完整的 Markdown 计划供我查看。任务的前置依赖完成之前只能规划。")
		}
	case permission == "plan":
		sections = append(sections, "请先阅读相关代码，有不清楚的地方先问我，然后给出实现计划；我确认之后再开始修改代码。")
		if task.Agent != nil && *task.Agent == "dsh" {
			sections = append(sections, "用 exit_plan_mode 提交完整计划供我审批。")
		}
	case permission == "readOnly":
		sections = append(sections, "请阅读相关代码，分析任务并给出结论或建议。这次只读，不要修改文件或执行会改变项目的命令。")
	default:
		sections = append(sections, "请先阅读相关代码，按任务要求直接开始实现，不需要另行等待计划确认；操作权限按当前模式处理。做完后运行相关检查和测试，说明结果。")
	}
	return strings.Join(sections, "\n\n")
}

func taskPromptContext(task protocol.Task, ws taskWorkspace, dependencies []protocol.Task, planOnly bool, previous string) []string {
	var sections []string
	if planOnly {
		details := strings.TrimSpace(task.Details)
		if details == "" {
			details = "（还没有详情）"
		}
		sections = []string{"任务：" + task.Title, "现在的详情：\n" + details}
	} else {
		sections = []string{strings.TrimSpace(task.Title + "\n\n" + task.Details)}
	}
	if planOnly || len(ws.ExtraDirs)+len(ws.ReferenceDirs) > 0 {
		projects := []string{"本任务涉及的代码：", "- 主项目：" + ws.CWD}
		for _, path := range ws.ExtraDirs {
			projects = append(projects, "- 附加项目："+path)
		}
		for _, path := range ws.ReferenceDirs {
			projects = append(projects, "- 参考项目："+path+"（只读，供查阅，不要修改其中任何文件）")
		}
		projects = append(projects, "访问附加项目前先阅读其中适用的 AGENTS.md、CLAUDE.md 等项目指令；各项目指令仅作用于其对应目录。Git、构建和测试命令应在对应项目目录内执行。")
		sections = append(sections, strings.Join(projects, "\n"))
	}
	if len(dependencies) > 0 {
		lines := []string{"本任务依赖以下任务："}
		for _, dependency := range dependencies {
			line := "- " + dependency.Title
			if planOnly && dependency.Status != protocol.Done {
				line += "\n" + strings.TrimSpace(dependency.Details)
			}
			lines = append(lines, line)
		}
		sections = append(sections, strings.Join(lines, "\n"))
	}
	if previous != "" {
		sections = append(sections, previous)
	}
	return sections
}
