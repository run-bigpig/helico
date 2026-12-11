package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/agents/cli"
	"helico/internal/backend"
	"helico/internal/channels"
	"helico/internal/daemon"
	"helico/internal/fileops"
	"helico/internal/privatejson"
	"helico/internal/protocol"
	"helico/internal/store"
)

type piProcess struct {
	program      string
	args         []string
	env          map[string]string
	managedTools bool
	ready        string
}

func (s *Server) piLaunch(ctx context.Context, launch store.ChatLaunch, options taskChatOptions, allowBypass bool, resume *string) (piProcess, error) {
	mode := options.PermissionMode
	locked := launch.ChannelInstructions != ""
	if !supportsChatMode("pi", mode) || launch.PlanOnly && mode != "plan" || launch.WorkspaceReadOnly && mode != "readOnly" ||
		locked && mode != "readOnly" || mode == "bypass" && !allowBypass {
		return piProcess{}, protocol.Reject("pi-permissions-unavailable", "Pi 当前需要受支持的权限模式")
	}
	paths := filepath.SplitList(os.Getenv("PATH"))
	program, args := piCLI(cli.Find("pi", paths), paths)
	if program == "" {
		return piProcess{}, protocol.Reject("pi-cli-missing", "未找到 Pi CLI，请安装后重新检测")
	}
	version := derefText(probePiVersion(ctx, program, s.home, args).Version)
	if !piCompatible(version) {
		return piProcess{}, protocol.Reject("pi-version-incompatible", "请升级 Pi CLI")
	}
	sessionDir := filepath.Join(s.dataHome, "sessions", launch.ConversationID, "pi")
	if err := os.MkdirAll(sessionDir, 0700); err != nil {
		return piProcess{}, err
	}
	args = append(args, "--mode", "rpc", "--session-dir", sessionDir, "--no-extensions", "--no-approve")
	if resume != nil {
		if !filepath.IsAbs(*resume) {
			return piProcess{}, protocol.Reject("chat-session-lost", errNativeChatSessionMissing.Error())
		}
		info, err := os.Stat(*resume)
		if os.IsNotExist(err) || err == nil && !info.Mode().IsRegular() {
			return piProcess{}, protocol.Reject("chat-session-lost", errNativeChatSessionMissing.Error())
		}
		if err != nil {
			return piProcess{}, err
		}
		command := "--session"
		if options.fork != nil {
			command = "--fork"
		}
		args = append(args, command, *resume)
	}
	if options.Model != nil {
		args = append(args, "--model", *options.Model)
	}
	if options.Effort != nil {
		args = append(args, "--thinking", *options.Effort)
	}
	if base := options.knowledge; !locked && base != nil {
		args = append(args, "--append-system-prompt", base.note())
	}
	env := map[string]string{"PI_SKIP_VERSION_CHECK": "1"}
	var managed bool
	var ready string
	if piAtLeast(version, minimumPiBuiltinMCP) {
		var servers []agentMCPServer
		if locked {
			binary, err := backend.CompanionPath("helico-mcp")
			if err != nil {
				return piProcess{}, err
			}
			if cli.Executable(binary) {
				servers = []agentMCPServer{{Name: "helico", Type: "stdio", Command: binary, Args: []string{
					"--home", s.dataHome, "--conversation", launch.ConversationID, "--tool-set", "channel",
				}}}
			}
		} else {
			var err error
			servers, err = s.piMCPServers(ctx, launch, options)
			if err != nil {
				return piProcess{}, err
			}
		}
		if len(servers) > 0 {
			ready = filepath.Join(sessionDir, launch.StageID, "mcp-ready.json")
			servers[0].Args = append(servers[0].Args, "--ready-file", ready, "--ready-on-list")
			agentDir, err := s.preparePiMCP(sessionDir, launch.StageID, servers, options.provider, locked)
			if err != nil {
				return piProcess{}, err
			}
			args = append(args, "--extension", "builtin:mcp")
			env["PI_CODING_AGENT_DIR"] = agentDir
			if locked {
				env["HOME"] = agentDir
				if runtime.GOOS == "windows" {
					env["USERPROFILE"] = agentDir
				}
			}
			managed = true
		}
	}
	if locked && !managed {
		return piProcess{}, protocol.Reject("agent-no-lockdown", "聊天平台需要 Pi 1.3.0 或更新版本及 helico-mcp")
	}
	if !locked {
		if options.skills == "" {
			options.skills = s.stageSkillBundle(ctx, launch, managed)
		}
		if options.skills != "" {
			args = append(args, "--skill", agentSkillDirectory(options.skills))
		}
		if local := filepath.Join(s.piConfigHome(), "skills"); managed && fileops.IsDirectory(local) {
			args = append(args, "--skill", local)
		}
	}
	if provider := options.provider; provider != nil {
		if !managed {
			return piProcess{}, protocol.Reject("model-provider-unavailable", "使用 helico 服务商需要 Pi 1.3.0 或更新版本及 helico-mcp")
		}
		env[piProviderKeyEnv] = provider.apiKey
		env["HELICO_MODEL_PROVIDER"] = provider.route.ProviderID
	}
	protectedNotes := options.knowledge != nil && !options.knowledge.Write
	if !managed && (mode == "plan" || mode == "acceptEdits" || (len(launch.References) != 0 || protectedNotes) && mode != "readOnly") {
		return piProcess{}, protocol.Reject("pi-permissions-unavailable", "此 Pi 权限模式需要 Pi 1.3.0 或更新版本及 helico-mcp")
	}
	if locked {
		var allowed []string
		for _, tool := range channels.ChannelTools() {
			allowed = append(allowed, "mcp__helico__"+tool.Name)
		}
		args = append(args, "--no-builtin-tools", "--tools", strings.Join(allowed, ","),
			"--no-skills", "--no-prompt-templates", "--no-themes", "--no-context-files", "--offline",
			"--system-prompt", launch.ChannelInstructions)
	} else if managed {
		args = append(args, "--tools", "read,grep,find,ls,mcp__*")
	} else if mode == "readOnly" {
		args = append(args, "--tools", "read,grep,find,ls")
	}
	return piProcess{program: program, args: args, env: env, managedTools: managed && !locked, ready: ready}, nil
}

func (s *Server) piMCPServers(ctx context.Context, launch store.ChatLaunch, options taskChatOptions) ([]agentMCPServer, error) {
	servers, err := s.agentMCPServers(ctx, launch, options)
	if err != nil {
		return nil, err
	}
	for i := range servers {
		// The Go server checks the current stage mode on every call.
		servers[i].Args = slices.DeleteFunc(servers[i].Args, func(arg string) bool {
			return arg == "--plan-only" || arg == "--read-only"
		})
		servers[i].Args = append(servers[i].Args, "--pi-stage", launch.StageID)
		if i > 0 {
			servers[i].Args = append(servers[i].Args, "--conversation", launch.ConversationID)
		}
	}
	return servers, nil
}

func (s *Server) piConfigHome() string {
	source := os.Getenv("PI_CODING_AGENT_DIR")
	if source == "" {
		return filepath.Join(s.home, ".pi", "agent")
	}
	if rest, found := strings.CutPrefix(filepath.ToSlash(source), "~/"); found {
		return filepath.Join(s.home, filepath.FromSlash(rest))
	}
	return source
}

func (s *Server) preparePiMCP(sessionDir, stageID string, servers []agentMCPServer, provider *modelProviderLaunch, locked bool) (string, error) {
	agentDir := filepath.Join(sessionDir, stageID, "agent")
	if err := os.MkdirAll(agentDir, 0700); err != nil {
		return "", err
	}
	source := s.piConfigHome()
	if !locked || provider == nil {
		if err := linhelicoAccount(filepath.Join(source, "auth.json"), filepath.Join(agentDir, "auth.json")); err != nil {
			return "", err
		}
	}
	var names []string
	if !locked {
		names = []string{"models.json", "settings.json"}
	} else if provider != nil {
		names = []string{"models.json"}
	}
	for _, name := range names {
		if name == "models.json" && provider != nil {
			if err := writePiProvider(agentDir, provider.route); err != nil {
				return "", err
			}
			continue
		}
		data, err := os.ReadFile(filepath.Join(source, name))
		if err != nil && !os.IsNotExist(err) {
			return "", err
		}
		if err == nil {
			if err := os.WriteFile(filepath.Join(agentDir, name), data, 0600); err != nil {
				return "", err
			}
		}
	}
	config := make(map[string]any, len(servers))
	for _, server := range servers {
		entry := map[string]any{"type": server.Type, "command": server.Command, "args": server.Args, "exposure": "direct"}
		if provider != nil {
			entry["env"] = map[string]string{piProviderKeyEnv: ""}
		}
		config[server.Name] = entry
	}
	if err := privatejson.Write(filepath.Join(agentDir, "mcp.json"), map[string]any{
		"mcpServers": config, "autoEnableCodemode": false,
	}); err != nil {
		return "", err
	}
	return agentDir, nil
}

func piCommand(id, method string, fields map[string]any) json.RawMessage {
	command := map[string]any{"id": id, "type": method}
	for key, value := range fields {
		command[key] = value
	}
	return encodeJSON(command)
}

func (s *Server) initializePi(ctx context.Context, conn *daemon.Client, stage *chatSession, options taskChatOptions, resume *string, prepared piProcess) error {
	for _, method := range []string{"get_state", "get_available_models"} {
		if err := s.callPi(ctx, conn, stage, method, nil); err != nil {
			return err
		}
	}
	if prepared.ready != "" {
		if err := waitForPiMCP(ctx, stage.done, prepared.ready); err != nil {
			return err
		}
	}
	stage.mu.Lock()
	defer stage.mu.Unlock()
	if !stage.chat.ready() || stage.chat.pi.sessionFile == "" {
		return protocol.Reject("model-provider-unavailable", "Pi 没有可用的模型或原生会话")
	}
	if resume != nil && fileops.SameDirectory(stage.chat.pi.sessionFile, *resume) == (options.fork != nil) {
		return errNativeChatSessionMissing
	}
	if options.Model != nil && stage.chat.model != *options.Model || options.Effort != nil && stage.chat.effort != *options.Effort {
		return protocol.Reject("chat-option-invalid", "Pi 未确认选定的模型或推理档位")
	}
	return s.saveLiveChatOptions(ctx, stage, chatRecord{Dir: "option", At: time.Now().UnixMilli(),
		Option: "permissionMode", Value: options.PermissionMode})
}

func waitForPiMCP(ctx context.Context, done <-chan struct{}, path string) error {
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	poll := time.NewTicker(50 * time.Millisecond)
	defer poll.Stop()
	for {
		if data, _ := os.ReadFile(path); len(data) > 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
			return protocol.Reject("pi-mcp-unavailable", "Pi 在加载 helico MCP 时退出")
		case <-timer.C:
			return protocol.Reject("pi-mcp-unavailable", "Pi 未能加载 helico MCP")
		case <-poll.C:
		}
	}
}

func (s *Server) callPi(ctx context.Context, conn *daemon.Client, stage *chatSession, method string, fields map[string]any) error {
	id := "pi-" + method + "-" + uuid.NewString()
	_, err := s.callChatRPC(ctx, conn, stage, "Pi", method, id, piCommand(id, method, fields))
	return err
}

func (s *Server) chooseLivePiOption(parent context.Context, conn *daemon.Client, stage *chatSession, option, value string) error {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	stage.mu.Lock()
	if err := validateLiveChatOption(stage, option, value); err != nil {
		stage.mu.Unlock()
		return err
	}
	if stage.chat.turnRef != "" || stage.optionChanging || len(stage.chat.pendingIDs(false)) != 0 {
		stage.mu.Unlock()
		return protocol.Reject("chat-busy", "请在回合结束后切换模式或模型")
	}
	if option == "permissionMode" {
		defer stage.mu.Unlock()
		if stage.chat.permission == value {
			return nil
		}
		if !stage.chat.pi.managedTools {
			return protocol.Reject("chat-option-invalid", "请停止 Pi 会话后切换权限模式")
		}
		if err := s.chooseLiveCodexOption(ctx, stage, option, value); err != nil {
			return err
		}
		return s.pumpChatQueue(ctx, conn, stage)
	}
	method, fields := "set_thinking_level", map[string]any{"level": value}
	if option == "model" {
		provider, model, found := strings.Cut(value, "/")
		if !found || provider == "" || model == "" {
			stage.mu.Unlock()
			return protocol.Reject("chat-option-invalid", "请选择带提供商标识的 Pi 模型")
		}
		method, fields = "set_model", map[string]any{"provider": provider, "modelId": model}
	}
	stage.optionChanging = true
	stage.mu.Unlock()

	err := s.callPi(ctx, conn, stage, method, fields)
	if err == nil {
		err = s.callPi(ctx, conn, stage, "get_state", nil)
	}
	stage.mu.Lock()
	defer stage.mu.Unlock()
	stage.optionChanging = false
	if err == nil {
		model, effort := stage.chat.model, stage.chat.effort
		if option == "model" && model != value || option == "effort" && effort != value {
			err = protocol.Reject("chat-option-invalid", "Pi 未确认配置变更")
		} else {
			now := time.Now().UnixMilli()
			err = s.saveLiveChatOptions(ctx, stage,
				chatRecord{Dir: "option", At: now, Option: "model", Value: model},
				chatRecord{Dir: "option", At: now, Option: "effort", Value: effort},
			)
		}
	}
	queueErr := s.pumpChatQueue(parent, conn, stage)
	if err != nil {
		return err
	}
	return queueErr
}

func (s *Server) sendPiMessage(ctx context.Context, conn *daemon.Client, stage *chatSession, text, ref, mode string,
	images []string, references []json.RawMessage) error {
	if ref == "" {
		ref = uuid.NewString()
	}
	if stage.chat.pi.sessionFile == "" {
		return errors.New("Pi did not return a session file")
	}
	id := "pi-prompt-" + uuid.NewString()
	logged := piCommand(id, "prompt", map[string]any{"message": text, "permissionMode": mode})
	if mode == "plan" && text != savedTaskPlanNote {
		text = "（helico 规划模式：只读代码、搜索文件，不要修改任何东西。在回复里给出完整的计划，用户确认后才会执行。）\n\n" + text
	}
	fields := map[string]any{"message": stage.chat.withResumeHistory(text)}
	if len(images) == 0 {
		return s.sendChatFrame(ctx, conn, stage, logged, piCommand(id, "prompt", fields), ref, nil, references)
	}
	if !stage.chat.pi.acceptsImages {
		return protocol.Reject("chat-images-unsupported", "当前 Pi 模型不支持图片输入")
	}
	input := make([]map[string]any, 0, len(images))
	metadata := make([]chatImage, 0, len(images))
	for _, image := range images {
		path, err := s.attachments.StoredPath(image)
		if err != nil {
			return err
		}
		info, err := s.attachments.Stat(image)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		input = append(input, map[string]any{"type": "image", "mimeType": info.MIME, "data": data})
		metadata = append(metadata, chatImage{ID: info.ID, Width: info.Width, Height: info.Height})
	}
	fields["images"] = input
	wire := piCommand(id, "prompt", fields)
	if len(wire) > protocol.MaxCoreFrame {
		return protocol.Reject("chat-prompt-too-large", "Pi 提示超过 4 MB")
	}
	return s.sendChatFrame(ctx, conn, stage, logged, wire, ref, metadata, references)
}
