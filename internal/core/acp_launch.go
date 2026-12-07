package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/agents/acp"
	"helico/internal/agents/jsonrpc"
	"helico/internal/agents/opencode"
	"helico/internal/daemon"
	"helico/internal/fileops"
	"helico/internal/process"
	"helico/internal/protocol"
	"helico/internal/store"
)

type acpLaunch struct {
	env            map[string]string
	servers        []acp.MCPServer
	ready          string
	dshModeControl bool
}

func acpIncludeDirectories(args []string, flag string, launch store.ChatLaunch, base *knowledgeBase) []string {
	extra := []string{launch.CWD}
	dirs := slices.Clone(launch.Projects)
	for _, path := range launch.Readable {
		dirs = append(dirs, filepath.Dir(path))
	}
	if base != nil {
		dirs = append(dirs, base.Path)
	}
	for _, dir := range dirs {
		if dir != "" && !slices.ContainsFunc(extra, func(root string) bool { return fileops.SameDirectory(root, dir) }) {
			args = append(args, flag, dir)
			extra = append(extra, dir)
		}
	}
	return args
}

func requireOpenCode(ctx context.Context) (string, error) {
	_, path := opencode.Find(filepath.SplitList(os.Getenv("PATH")))
	if path == "" {
		return "", protocol.Reject("opencode-cli-missing", "未找到 OpenCode，请安装后重新检测")
	}
	version := opencode.ProbeVersion(ctx, path)
	if version.Version == nil || !opencode.Compatible(*version.Version) {
		return "", protocol.Reject("opencode-upgrade-required", "请升级 OpenCode，helico 需要 2.0 以上版本")
	}
	return path, nil
}

func (s *Server) readOpenCodeCatalog(parent context.Context) *chatCatalog {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	program, err := requireOpenCode(ctx)
	if err != nil {
		return nil
	}
	dir := filepath.Join(s.dataHome, "sessions", "catalog")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil
	}
	command := exec.CommandContext(ctx, program, "api", "--standalone", "GET", "/api/model", "--param", "location[directory]="+dir)
	command.Dir, command.WaitDelay = dir, time.Second
	command.Env = append(command.Environ(), "OPENCODE_DISABLE_AUTOUPDATE=1")
	process.HideConsole(command)
	output := process.LimitedBuffer{Limit: 1 << 20}
	command.Stdout = &output
	if err := command.Run(); err != nil || output.Overflow {
		return nil
	}
	var result struct {
		Data []struct {
			ProviderID, ID, Name string
			Enabled              bool
			Variants             []struct{ ID string }
		}
	}
	if json.Unmarshal([]byte(output.String()), &result) != nil {
		return nil
	}
	models := []chatModel{}
	for _, model := range result.Data {
		if !model.Enabled || model.ID == "" || model.ProviderID == "" {
			continue
		}
		efforts := []string{}
		for _, variant := range model.Variants {
			if variant.ID != "" && !slices.Contains(efforts, variant.ID) {
				efforts = append(efforts, variant.ID)
			}
		}
		if len(efforts) > 0 && !slices.Contains(efforts, "default") {
			efforts = append(efforts, "default")
		}
		name := model.Name
		if name == "" {
			name = model.ID
		}
		models = append(models, chatModel{ID: model.ProviderID + "/" + model.ID, Label: model.ProviderID + "/" + name, Efforts: efforts})
	}
	if len(models) == 0 {
		return nil
	}
	return &chatCatalog{Models: models}
}

func (s *Server) openCodeLaunch(ctx context.Context, launch store.ChatLaunch, options taskChatOptions, allowBypass bool) (acpLaunch, error) {
	settings, err := s.agentMCPServers(ctx, launch, options)
	if err != nil {
		return acpLaunch{}, err
	}
	prepared := acpLaunch{env: map[string]string{"OPENCODE_DISABLE_AUTOUPDATE": "1"}, servers: []acp.MCPServer{}}
	type rule struct {
		Action   string `json:"action"`
		Resource string `json:"resource"`
		Effect   string `json:"effect"`
	}
	type agent struct {
		Description string `json:"description,omitempty"`
		Mode        string `json:"mode,omitempty"`
		Permissions []rule `json:"permissions"`
	}
	readable, fenced := []rule{}, []rule{}
	for _, reference := range launch.References {
		resource := filepath.ToSlash(reference) + "/*"
		readable = append(readable, rule{"external_directory", resource, "allow"})
		fenced = append(fenced, rule{"edit", resource, "deny"})
	}
	if base := options.knowledge; base != nil {
		roots := []string{base.Path}
		if real, err := dshExistingPath(base.Path); err == nil && real != base.Path {
			roots = append(roots, real)
		}
		for _, root := range roots {
			resource := strings.TrimRight(filepath.ToSlash(root), "/") + "/*"
			readable = append(readable, rule{"external_directory", resource, "allow"})
			if !base.Write {
				fenced = append(fenced, rule{"edit", resource, "deny"})
			}
		}
	}
	agents := map[string]agent{
		"helico-readonly": {"Read and answer without editing (helico)", "primary",
			append([]rule{{"edit", "*", "deny"}, {"shell", "*", "ask"}, {"external_directory", "*", "ask"}}, readable...)},
		"helico-auto": {"Edit and run commands within the project (helico)", "primary",
			append([]rule{{"edit", "*", "allow"}, {"shell", "*", "allow"}, {"external_directory", "*", "deny"},
				{"read", "*.env", "deny"}, {"read", "*.env.*", "deny"}, {"read", "*.env.example", "allow"}}, append(slices.Clone(readable), fenced...)...)},
	}
	if len(readable) > 0 {
		agents["build"] = agent{Permissions: append(slices.Clone(readable), fenced...)}
	}
	if allowBypass && !launch.PlanOnly && !launch.WorkspaceReadOnly {
		agents["helico-bypass"] = agent{"Allow tools without prompting (helico)", "primary", append([]rule{{"*", "*", "allow"}}, fenced...)}
	}
	config := map[string]any{"agents": agents}
	if options.skills != "" {
		config["skills"] = []string{agentSkillDirectory(options.skills)}
	}
	for _, server := range settings {
		if server.Name != "helico" {
			prepared.servers = append(prepared.servers, acp.MCPServer{
				Name: server.Name, Command: server.Command, Args: server.Args, Env: []acp.MCPEnvVar{},
			})
			continue
		}
		prepared.ready = filepath.Join(s.dataHome, "sessions", launch.ConversationID, launch.StageID+"-opencode-mcp.json")
		args := append([]string{server.Command}, server.Args...)
		args = append(args, "--ready-file", prepared.ready, "--ready-on-list")
		config["mcp"] = map[string]any{"servers": map[string]any{"helico": map[string]any{
			"type": "local", "command": args, "environment": map[string]string{}, "codemode": false,
		}}}
	}
	if provider := options.provider; provider != nil {
		prepared.env["HELICO_PROVIDER_API_KEY"] = provider.apiKey
		route := provider.route
		name := "helico-" + route.ProviderID
		base, pkg := strings.TrimRight(route.BaseURL, "/"), "@ai-sdk/openai-compatible"
		headers := maps.Clone(route.Headers)
		switch route.Wire {
		case "anthropic":
			pkg = "@ai-sdk/anthropic"
			base = strings.TrimSuffix(strings.TrimSuffix(base, "/messages"), "/v1") + "/v1"
			if route.Anthropic != nil && route.Anthropic.Auth == "auth_token" {
				if headers == nil {
					headers = make(map[string]string)
				}
				headers["authorization"] = "Bearer {env:HELICO_PROVIDER_API_KEY}"
			}
		case "openai-responses":
			pkg = "@ai-sdk/openai"
		}
		models := make(map[string]any, len(route.Models))
		for _, model := range route.Models {
			entry := map[string]any{"name": model.ID}
			if model.Label != nil {
				entry["name"] = *model.Label
			}
			if model.ContextWindow != nil {
				output := min(16384, *model.ContextWindow)
				if model.MaxOutput != nil {
					output = *model.MaxOutput
				}
				entry["limit"] = map[string]int{"context": *model.ContextWindow, "output": output}
			}
			if len(model.Efforts) > 0 {
				entry["reasoning"] = true
			}
			if isTrue(model.Images) {
				entry["modalities"] = map[string][]string{"input": {"text", "image"}, "output": {"text"}}
			}
			models[model.ID] = entry
		}
		providerOptions := map[string]any{"baseURL": base, "apiKey": "{env:HELICO_PROVIDER_API_KEY}"}
		if len(headers) > 0 {
			providerOptions["headers"] = headers
		}
		config["provider"] = map[string]any{name: map[string]any{"npm": pkg, "name": name, "options": providerOptions, "models": models}}
		config["model"], config["small_model"] = name+"/"+route.DefaultModel, name+"/"+route.SmallModel
	}
	prepared.env["OPENCODE_CONFIG_CONTENT"] = string(encodeJSON(config))
	return prepared, nil
}

func (s *Server) initializeACP(ctx context.Context, conn *daemon.Client, stage *chatSession, launch store.ChatLaunch, options taskChatOptions, prepared acpLaunch, resume *string) error {
	reply, err := s.callCodex(ctx, conn, stage, acpRequest(stage.chat.agent+"-init", "initialize", acpInitialize(stage.chat.agent)))
	if err != nil {
		return err
	}
	capabilities, err := acp.ReadCapabilities(reply.Result)
	if err != nil {
		return err
	}
	auth := ""
	switch stage.chat.agent {
	case "opencode":
		auth = "opencode-login"
	case "antigravity":
		auth = "oauth-personal"
	case "cursor":
		auth = "cursor_login"
	}
	if auth != "" && slices.Contains(capabilities.AuthMethods, auth) {
		if _, err := s.callCodex(ctx, conn, stage, acpRequest(stage.chat.agent+"-auth", "authenticate", map[string]string{"methodId": auth})); err != nil {
			return err
		}
	} else if stage.chat.agent != "gemini" && stage.chat.agent != "kimi" && stage.chat.agent != "codebuddy" && len(capabilities.AuthMethods) > 0 {
		return errors.New(stage.chat.agent + " 未提供可用的 ACP 登录方式")
	}
	method := "session/new"
	params := acp.SessionParams{CWD: launch.CWD, MCPServers: prepared.servers}
	if capabilities.Directories {
		if len(launch.Projects) > 1 {
			params.AdditionalDirectories = slices.Clone(launch.Projects[1:])
		}
		if base := options.knowledge; base != nil && (base.Write || stage.chat.agent == "kimi") &&
			!slices.Contains(params.AdditionalDirectories, base.Path) {
			params.AdditionalDirectories = append(params.AdditionalDirectories, base.Path)
		}
		if stage.chat.agent == "kimi" {
			for _, path := range launch.Readable {
				dir := filepath.Dir(path)
				if dir != launch.CWD && !slices.Contains(params.AdditionalDirectories, dir) {
					params.AdditionalDirectories = append(params.AdditionalDirectories, dir)
				}
			}
		}
	}
	if resume != nil {
		switch {
		case options.fork != nil && capabilities.Fork:
			method = "session/fork"
		case options.fork != nil:
			return errNativeChatSessionMissing
		case capabilities.OpenExisting == "":
			return fmt.Errorf("%w: %s CLI 不支持原生会话恢复", errNativeChatSessionMissing, stage.chat.agent)
		default:
			method = capabilities.OpenExisting
		}
		params.SessionID = *resume
	}
	for attempt := 0; ; attempt++ {
		id := stage.chat.agent + "-session"
		if attempt != 0 {
			id += "-" + strconv.Itoa(attempt)
		}
		reply, err = s.callCodex(ctx, conn, stage, acpRequest(id, method, params))
		var details struct{ ErrorName string }
		if stage.chat.agent != "opencode" || reply.Error == nil || attempt >= 3 || json.Unmarshal(reply.Error.Data, &details) != nil ||
			details.ErrorName != "ServiceUnavailableError" {
			break
		}
		// The CLI's internal server activates location services in the background.
		// Its first lookup may time out while Windows is still starting its Git processes.
		pause := time.NewTimer(time.Duration(attempt+1) * time.Second)
		select {
		case <-ctx.Done():
			pause.Stop()
			return ctx.Err()
		case <-stage.done:
			pause.Stop()
			return errors.New("OpenCode 已退出")
		case <-pause.C:
		}
	}
	if err != nil {
		message := err.Error()
		if stage.chat.agent == "cursor" && reply.Error != nil {
			var detail struct{ Message string }
			if json.Unmarshal(reply.Error.Data, &detail) == nil && detail.Message != "" {
				message = detail.Message
			}
		}
		message = strings.ToLower(message)
		if resume != nil && (strings.Contains(message, "not found") || strings.Contains(message, "not resumable") ||
			(stage.chat.agent == "cursor" || stage.chat.agent == "kimi") && strings.Contains(message, "unknown sessionid") ||
			stage.chat.agent == "codearts" && reply.Error != nil && reply.Error.Code == -32002) {
			return errNativeChatSessionMissing
		}
		if stage.chat.agent == "opencode" && reply.Error != nil && reply.Error.Code == -32000 {
			return errors.New("OpenCode 未登录，请先在终端里登录")
		}
		if stage.chat.agent == "kimi" && reply.Error != nil && reply.Error.Code == -32000 {
			return errors.New("Kimi Code 未登录，请先在终端运行 kimi login")
		}
		return err
	}
	stage.mu.Lock()
	opened := stage.chat.threadID
	stage.mu.Unlock()
	if opened == "" || resume != nil && (opened == *resume) == (options.fork != nil) {
		return errors.New(stage.chat.agent + " 没有返回预期的会话 ID")
	}
	if stage.chat.agent == "cursor" {
		if _, err := s.callCodex(ctx, conn, stage, acpRequest("cursor-models", "cursor/list_available_models", map[string]any{})); err != nil {
			return err
		}
	}
	for _, selection := range []struct{ option, value string }{
		{"permissionMode", options.PermissionMode}, {"model", derefText(options.Model)}, {"effort", derefText(options.Effort)},
	} {
		if selection.value == "" {
			continue
		}
		stage.mu.Lock()
		frame, needed, err := stage.chat.acpOption(selection.option, selection.value)
		stage.mu.Unlock()
		if err != nil {
			return err
		}
		if needed {
			if _, err := s.callCodex(ctx, conn, stage, frame); err != nil {
				return err
			}
			stage.mu.Lock()
			_, needed, err = stage.chat.acpOption(selection.option, selection.value)
			stage.mu.Unlock()
			if err != nil {
				return err
			}
			if needed {
				return protocol.Reject("chat-option-invalid", stage.chat.agent+" 未确认配置变更")
			}
		}
	}
	if prepared.ready == "" {
		return nil
	}
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	poll := time.NewTicker(50 * time.Millisecond)
	defer poll.Stop()
	for {
		if data, _ := os.ReadFile(prepared.ready); len(data) > 0 {
			settle := time.NewTimer(1500 * time.Millisecond)
			defer settle.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-stage.done:
				return errors.New(stage.chat.agent + " 已退出")
			case <-settle.C:
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-stage.done:
			return errors.New(stage.chat.agent + " 已退出")
		case <-timer.C:
			if stage.chat.agent == "dsh" {
				return protocol.Reject("dsh-mcp-unavailable", "DeepSeek Harness 未能加载 helico MCP")
			}
			if stage.chat.agent == "gemini" {
				return protocol.Reject("gemini-mcp-unavailable", "Gemini CLI 未能加载 helico MCP")
			}
			if stage.chat.agent == "cursor" {
				return protocol.Reject("cursor-mcp-unavailable", "Cursor CLI 未能加载 helico MCP")
			}
			return protocol.Reject("opencode-mcp-unavailable", "OpenCode 未能加载 helico MCP")
		case <-poll.C:
		}
	}
}

func derefText(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func (c *chatDriver) acpOption(option, value string) (jsonrpc.Frame, bool, error) {
	category, wanted := option, value
	switch option {
	case "permissionMode":
		modes := c.offeredModes
		if c.agent == "dsh" {
			modes = c.dshModes()
		}
		if !slices.Contains(modes, value) {
			return jsonrpc.Frame{}, false, protocol.Reject("chat-option-invalid", "此阶段不支持 "+value)
		}
		if c.agent == "dsh" {
			return jsonrpc.Frame{}, false, nil
		}
		category, wanted = "mode", acpVendorModes(c.agent)[value]
	case "effort":
		category = "thought_level"
	}
	for _, config := range c.acp.config {
		if config.Category != category {
			continue
		}
		if config.CurrentValue == wanted {
			return jsonrpc.Frame{}, false, nil
		}
		if !slices.ContainsFunc(config.Values, func(value acp.Value) bool { return value.Value == wanted }) {
			break
		}
		method := "session/set_config_option"
		params := map[string]string{"sessionId": c.threadID, "configId": config.ID, "value": wanted}
		if config.Legacy {
			switch category {
			case "mode":
				method, params = "session/set_mode", map[string]string{"sessionId": c.threadID, "modeId": wanted}
			case "model":
				method, params = "session/set_model", map[string]string{"sessionId": c.threadID, "modelId": wanted}
			}
		}
		return acpRequest(c.agent+"-config-"+uuid.NewString(), method, params), true, nil
	}
	return jsonrpc.Frame{}, false, protocol.Reject("chat-option-invalid", c.agent+" 没有提供 "+option+": "+value)
}

func (s *Server) sendACPMessage(ctx context.Context, conn *daemon.Client, stage *chatSession, conversation store.Conversation, text, ref string, images []string, references []json.RawMessage) error {
	if len(images) > 0 && !stage.chat.acp.capabilities.Images {
		return protocol.Reject("chat-images-unsupported", "此 "+stage.chat.agent+" CLI 不支持图片输入")
	}
	if ref == "" {
		ref = uuid.NewString()
	}
	id := stage.chat.agent + "-prompt-" + strconv.Itoa(stage.chat.turns+1)
	params := func(prompt []map[string]string) map[string]any {
		return map[string]any{"sessionId": stage.chat.threadID, "prompt": prompt}
	}
	logged := acpRequest(id, "session/prompt", params([]map[string]string{{"type": "text", "text": text}}))
	wireText := stage.chat.withResumeHistory(stage.chat.withKnowledgeNote(text))
	if stage.chat.turns == 0 {
		if handoff := stage.chat.acp.cursorHandoff; handoff != "" {
			wireText = handoffPrefix + handoff + handoffSuffix + "\n\n" + wireText
		}
		if profile, err := readAgentProfile(conversation.Profile); err == nil && profile.Name != "" {
			wireText = "你是用户配置的智能体「" + profile.Name + "」。\n" + profile.Instructions + "\n\n" + wireText
		}
		if stage.chat.agent == "codearts" || stage.chat.agent == "gemini" || stage.chat.agent == "kimi" || stage.chat.agent == "antigravity" {
			var projects []string
			if json.Unmarshal(conversation.ProjectPaths, &projects) == nil {
				extra := slices.DeleteFunc(projects, func(path string) bool { return path == conversation.WorkspacePath || path == "" })
				if len(extra) > 0 {
					wireText = "此会话还包含以下项目，请按绝对路径访问；命令分别指定各项目的工作目录：\n- " +
						strings.Join(extra, "\n- ") + "\n\n" + wireText
				}
			}
		}
	}
	prompt := []map[string]string{{"type": "text", "text": wireText}}
	input := make([]chatImage, 0, len(images))
	for _, image := range images {
		info, err := s.attachments.Stat(image)
		if err != nil {
			return err
		}
		path, err := s.attachments.StoredPath(image)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		prompt = append(prompt, map[string]string{"type": "image", "mimeType": info.MIME, "data": base64.StdEncoding.EncodeToString(data)})
		input = append(input, chatImage{ID: info.ID, Width: info.Width, Height: info.Height})
	}
	wire := encodeJSON(acpRequest(id, "session/prompt", params(prompt)))
	if len(wire) > protocol.MaxCoreFrame {
		return protocol.Reject("chat-prompt-too-large", fmt.Sprintf("%s 提示超过 %d MB", stage.chat.agent, protocol.MaxCoreFrame>>20))
	}
	return s.sendChatFrame(ctx, conn, stage, encodeJSON(logged), wire, ref, input, references)
}
