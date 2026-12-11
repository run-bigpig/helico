package core

import (
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/google/uuid"

	"helico/internal/agents/accounts"
	"helico/internal/agents/codex"
	"helico/internal/daemon"
	"helico/internal/protocol"
	"helico/internal/store"
)

type chatLaunchPlan struct {
	method        string
	command       daemon.Launch
	options       taskChatOptions
	acp           acpLaunch
	pi            piProcess
	codexMCP      []codex.MCPServer
	zcodeProvider bool
}

func (s *Server) launchAgentChat(ctx context.Context, conn *daemon.Client, launch store.ChatLaunch,
	options taskChatOptions, allowBypass bool, resume *string) (*chatSession, error) {
	releaseCLI, err := s.admitAgentCLI(launch.Agent)
	if err != nil {
		return nil, err
	}
	defer releaseCLI()
	releaseGit, err := s.admitGitAgent(ctx, launch.Projects...)
	if err != nil {
		return nil, err
	}
	defer releaseGit()
	launch.StageID = uuid.NewString()
	plan, err := s.prepareChatLaunch(ctx, &launch, options, allowBypass, resume)
	keepZCodeProvider := false
	if plan.zcodeProvider {
		defer func() {
			if !keepZCodeProvider {
				s.removeZCodeProvider(launch.ConversationID, launch.StageID)
			}
		}()
	}
	if err != nil {
		return nil, err
	}
	useWSLLaunchPath(&plan.command)
	locked := launch.ChannelInstructions != ""
	if s.wire.enabled.Load() {
		s.recordWire(launch.ConversationID, launch.StageID, wireInput{"spawn", string(encodeJSON(map[string]any{
			"command": plan.command.Command, "args": append([]string{}, plan.command.Args...), "cwd": plan.command.Cwd,
		}))})
	}
	var spawned struct{ SessionID string }
	err = conn.Call(ctx, plan.method, plan.command, &spawned)
	if err != nil {
		return nil, protocol.Reject("agent-start-failed", err.Error())
	}
	modes := chatPermissionModes(launch.Agent, launch.PlanOnly, locked || launch.WorkspaceReadOnly, allowBypass)
	stage, err := s.chatStage(launch.Agent, launch.ConversationID, spawned.SessionID, launch.StageID, launch.CWD,
		launch.References, modes, true, locked, launch.ProviderRoute)
	if err == nil && options.resumeHistory != "" {
		// Record this before attaching the stage so both daemon replay and an idle restart
		// can restore the context until the first actual user message consumes it.
		record := chatRecord{Dir: "resume-history", At: time.Now().UnixMilli(), Value: options.resumeHistory}
		err = appendChatRecords(stage.logPath, []chatRecord{record})
		stage.chat.apply(record)
	}
	if err == nil && options.inheritedModel {
		binding := accounts.ModelBinding{Model: *options.Model, ModelProvider: options.ModelProvider, Effort: options.Effort}
		record := chatRecord{Dir: "agent-default-model", At: time.Now().UnixMilli(), Frame: encodeJSON(binding)}
		err = appendChatRecords(stage.logPath, []chatRecord{record})
		stage.chat.apply(record)
	}
	if err == nil {
		stage.account = derefText(launch.Account)
		stage.helperOf = launch.HelperOf
		launch.SessionID = spawned.SessionID
		launch.ChatOptions = storedChatOptions(launch.Agent, launch.ChatOptions, options, allowBypass)
		err = s.db.AttachChatStage(ctx, launch)
	}
	if err != nil {
		s.killTaskChat(conn, spawned.SessionID)
		return nil, err
	}
	stage.handoffStarting = launch.HandoffFrom != ""
	if base := plan.options.knowledge; base != nil {
		record := chatRecord{Dir: "knowledge", At: time.Now().UnixMilli(), Value: string(encodeJSON(base))}
		if err := appendChatRecords(stage.logPath, []chatRecord{record}); err != nil {
			s.discardChatLaunch(conn, stage)
			return nil, err
		}
		stage.chat.apply(record)
	}
	s.chatSessions.Store(stage.sessionID, stage)
	if plan.acp.dshModeControl || plan.pi.managedTools {
		option := "dsh-mode"
		if plan.pi.managedTools {
			option = "pi-managed-tools"
		}
		record := chatRecord{Dir: "option", At: time.Now().UnixMilli(), Option: option, Value: options.PermissionMode}
		stage.mu.Lock()
		err := appendChatRecords(stage.logPath, []chatRecord{record})
		if err == nil {
			stage.chat.apply(record)
		}
		stage.mu.Unlock()
		if err != nil {
			s.discardChatLaunch(conn, stage)
			return nil, err
		}
	}
	if err := s.attachChat(ctx, conn, stage); err != nil {
		s.discardChatLaunch(conn, stage)
		return nil, err
	}
	s.broadcastConversation(ctx, launch.ConversationID)
	timeout := 30 * time.Second
	if usesACP(launch.Agent) || launch.Agent == "zcode" || launch.Agent == "pi" {
		timeout = 60 * time.Second
	}
	if launch.Agent == "antigravity" {
		timeout = 6 * time.Minute
	}
	initCtx, cancel := context.WithTimeout(ctx, timeout)
	switch {
	case launch.Agent == "claude":
		err = s.initializeClaude(initCtx, conn, stage, plan.options, resume)
	case usesACP(launch.Agent):
		err = s.initializeACP(initCtx, conn, stage, launch, plan.options, plan.acp, resume)
	case launch.Agent == "zcode":
		err = s.initializeZCode(initCtx, conn, stage, launch, plan.options, resume)
	case launch.Agent == "pi":
		err = s.initializePi(initCtx, conn, stage, plan.options, resume, plan.pi)
	default:
		err = s.initializeTaskCodex(initCtx, conn, stage, launch.CWD, plan.options, resume, launch.Profile, launch.ChannelInstructions, plan.codexMCP)
	}
	cancel()
	if err != nil {
		s.discardChatLaunch(conn, stage)
		if errors.Is(err, errNativeChatSessionMissing) {
			return nil, protocol.Reject("chat-session-lost", err.Error())
		}
		return nil, protocol.Reject("agent-start-failed", err.Error())
	}
	keepZCodeProvider = true
	return stage, nil
}

func (s *Server) prepareChatLaunch(ctx context.Context, launch *store.ChatLaunch,
	options taskChatOptions, allowBypass bool, resume *string) (chatLaunchPlan, error) {
	spawn := "spawnPipe"
	program := launch.Agent
	env := map[string]string{}
	var args []string
	var acpPrepared acpLaunch
	var piPrepared piProcess
	var plan chatLaunchPlan
	var err error
	agentOptions := options
	locked := launch.ChannelInstructions != ""
	personal := !locked && (len(launch.Channel) == 0 || string(launch.Channel) == "null")
	if personal {
		// Pi prepares its bundle once its CLI version and MCP tools are known.
		if supportsManagedSkills(launch.Agent) && launch.Agent != "pi" {
			agentOptions.skills = s.stageSkillBundle(ctx, *launch, browserSkillAvailable())
		}
		agentOptions.knowledge = s.stageKnowledgeBase(*launch)
	}
	if resume != nil && slices.Contains([]string{"codebuddy", "kimi", "zcode", "codearts"}, launch.Agent) {
		// A resumed vendor session can keep the directories granted when it was created.
		if err := s.checkNativeKnowledgeScope(ctx, *launch, *resume, agentOptions.knowledge); err != nil {
			return plan, err
		}
	}
	if provider := options.provider; provider != nil {
		launch.ProviderRoute = encodeJSON(provider.route)
		if agentOptions.Model == nil {
			model := provider.route.defaultFor(launch.Agent)
			agentOptions.Model = &model
		}
	}
	switch {
	case launch.Agent == "claude" && locked:
		spawn = "spawnPipeClean"
		args, err = s.lockedClaudeArgs(*launch, agentOptions, resume)
	case launch.Agent == "claude":
		args, err = s.claudeArgs(ctx, *launch, agentOptions, allowBypass, resume)
	case (usesACP(launch.Agent) || launch.Agent == "zcode") && locked:
		return plan, protocol.Reject("agent-unavailable", launch.Agent+" channel execution is unavailable")
	case launch.Agent == "dsh":
		var command dshCommand
		command, err = requireDSH(ctx)
		if err == nil {
			program = command.program
			args, acpPrepared, err = s.dshLaunch(ctx, *launch, agentOptions, allowBypass)
			args = append(command.args, args...)
			maps.Copy(env, acpPrepared.env)
		}
	case launch.Agent == "opencode":
		program, err = requireOpenCode(ctx)
		if err == nil {
			args = []string{"acp"}
			acpPrepared, err = s.openCodeLaunch(ctx, *launch, agentOptions, allowBypass)
			maps.Copy(env, acpPrepared.env)
		}
	case launch.Agent == "codearts":
		program, args, acpPrepared, err = s.codeArtsLaunch(ctx, *launch, agentOptions)
		maps.Copy(env, acpPrepared.env)
	case launch.Agent == "gemini":
		program, args, acpPrepared, err = s.geminiLaunch(ctx, *launch, agentOptions)
	case launch.Agent == "kimi":
		program, args, acpPrepared, err = s.kimiLaunch(ctx, *launch, agentOptions)
	case launch.Agent == "codebuddy":
		program, args, acpPrepared, err = s.codeBuddyLaunch(ctx, *launch, agentOptions)
	case launch.Agent == "antigravity":
		program, args, acpPrepared, err = s.antigravityLaunch(ctx, *launch, agentOptions)
		maps.Copy(env, acpPrepared.env)
	case launch.Agent == "cursor":
		program, args, acpPrepared, err = s.cursorLaunch(ctx, *launch, agentOptions)
	case launch.Agent == "zcode":
		program, args, err = zcodeLaunch(*launch, agentOptions, allowBypass)
		if err == nil && agentOptions.provider != nil {
			plan.zcodeProvider = true
			env, err = s.prepareZCodeProvider(*launch, *agentOptions.provider)
		}
	case launch.Agent == "pi":
		if locked {
			spawn = "spawnPipeClean"
		}
		piPrepared, err = s.piLaunch(ctx, *launch, agentOptions, allowBypass, resume)
		program, args = piPrepared.program, piPrepared.args
		maps.Copy(env, piPrepared.env)
	case locked:
		spawn = "spawnPipeClean"
		args, env, err = s.lockedCodexLaunch(ctx, *launch)
	default:
		args = []string{"app-server"}
		plan.codexMCP, err = s.codexMCPServers(ctx, *launch, options)
	}
	if err != nil {
		return plan, err
	}
	if provider := options.provider; provider != nil {
		if launch.Agent == "claude" {
			maps.Copy(env, provider.claudeEnvironment())
		} else if launch.Agent == "codex" {
			overrides, providerEnv := provider.codexOverrides(*agentOptions.Model)
			args = append(args, overrides...)
			maps.Copy(env, providerEnv)
		}
	}
	if (!locked || launch.Agent == "claude") && options.provider == nil {
		account, accountEnv, err := s.prepareAgentAccount(launch.Agent, options.Account)
		if err != nil {
			return plan, err
		}
		if options.fork != nil && normalizeForkAccount(account) != normalizeForkAccount(options.fork.account) {
			return plan, protocol.Reject("chat-session-lost", "the fork point belongs to another agent account")
		}
		launch.Account = optionalText(account)
		maps.Copy(env, accountEnv)
		if locked && account == "default" {
			maps.Copy(env, accounts.Environment("claude", os.Getenv("CLAUDE_CONFIG_DIR")))
		}
	}
	env["HELICO_OWNER"] = "conversation:" + launch.ConversationID
	if personal && !supportsManagedSkills(launch.Agent) && browserSkillAvailable() {
		s.installLocalBrowserSkill(launch.Agent, env)
	}
	s.prepareImageCLI(*launch, env)

	plan.method = spawn
	plan.command = daemon.Launch{Command: program, Args: args, Cwd: launch.CWD, Agent: launch.Agent, Env: env}
	plan.options = agentOptions
	plan.acp = acpPrepared
	plan.pi = piPrepared
	return plan, nil
}

func (s *Server) discardChatLaunch(conn *daemon.Client, stage *chatSession) {
	s.killTaskChat(conn, stage.sessionID)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), 5*time.Second)
	defer cancel()
	stage.mu.Lock()
	err := s.db.DiscardChatStage(ctx, stage.conversationID, stage.chat.stageID, stage.sessionID)
	if err == nil {
		if !stage.exited {
			stage.exited = true
			close(stage.done)
		}
		s.chatSessions.Delete(stage.sessionID)
		_ = os.Remove(stage.logPath)
	}
	stage.mu.Unlock()
	if err == nil {
		_ = conn.Call(ctx, "release", map[string]string{"sessionId": stage.sessionID}, nil)
		s.broadcastConversation(ctx, stage.conversationID)
	}
}
