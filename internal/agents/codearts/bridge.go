package codearts

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"helico/internal/protocol"
)

type rpcFrame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  any             `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (failure *rpcError) Error() string { return failure.Message }

func invalid(message string) error { return &rpcError{-32602, message} }

type bridge struct {
	ctx       context.Context
	vendor    *Vendor
	skillDirs []string
	output    *json.Encoder
	write     sync.Mutex
	cancel    context.CancelFunc

	mu       sync.Mutex
	sessions map[string]*session
	parents  map[string]string
	roles    map[string]string
	parts    map[string]partState
	tools    map[string]bool
	answers  map[string]chan permissionOutcome
	serial   int
}

type session struct {
	id, cwd              string
	model, mode, variant string
	models               []sessionModel
	modes                []optionValue
	commands             []vendorCommand
	skills               []skill
	turn                 *activeTurn
	permissions          []permissionRequest
	permissionRunning    bool
}

type activeTurn struct {
	idle      chan struct{}
	submitted chan struct{}
	cancelled bool
	failure   string
}

func Serve(parent context.Context, program, cwd string, env map[string]string, stdin io.Reader, stdout io.Writer) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	directories, env := skillDirectories(cwd, env)
	b := &bridge{ctx: ctx, cancel: cancel, skillDirs: directories, output: json.NewEncoder(stdout),
		sessions: make(map[string]*session), parents: make(map[string]string),
		roles: make(map[string]string), parts: make(map[string]partState),
		tools: make(map[string]bool), answers: make(map[string]chan permissionOutcome)}
	requests := make(chan struct {
		ID     json.RawMessage
		Method string
		Params json.RawMessage
		Result json.RawMessage
	})
	receiveErr := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(stdin)
		scanner.Buffer(make([]byte, 64*1024), protocol.MaxCoreFrame)
		defer close(requests)
		for scanner.Scan() {
			var request struct {
				ID     json.RawMessage
				Method string
				Params json.RawMessage
				Result json.RawMessage
			}
			if json.Unmarshal(scanner.Bytes(), &request) != nil {
				continue
			}
			select {
			case requests <- request:
			case <-ctx.Done():
				return
			}
		}
		receiveErr <- scanner.Err()
	}()

	initReady := make(chan struct{})
	vendorStopped := make(chan struct{})
	var launchErr error
	go func() {
		defer close(vendorStopped)
		vendor, err := StartVendor(ctx, program, cwd, env)
		if err != nil {
			launchErr = err
			close(initReady)
			return
		}
		defer vendor.Close()
		b.vendor = vendor
		defer func() {
			select {
			case <-initReady:
				b.cancel()
			default:
				launchErr = errors.New("CodeArts 本地服务的事件流未启动")
				close(initReady)
			}
		}()
		for {
			_ = vendor.events(ctx, func() {
				select {
				case <-initReady:
				default:
					close(initReady)
				}
			}, b.event)
			select {
			case <-ctx.Done():
				return
			case <-vendor.done:
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
	}()

	var handlers sync.WaitGroup
	defer func() {
		cancel()
		handlers.Wait()
		<-vendorStopped
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case request, ok := <-requests:
			if !ok {
				return <-receiveErr
			}
			if request.Method == "" {
				b.answer(request.ID, request.Result)
				continue
			}
			handlers.Go(func() {
				id, method := request.ID, request.Method
				select {
				case <-ctx.Done():
					return
				case <-initReady:
				}
				if len(id) == 0 {
					if method == "session/cancel" && launchErr == nil {
						b.abort(request.Params)
					}
					return
				}
				result, err := any(nil), launchErr
				if err == nil {
					result, err = b.handle(method, request.Params)
				}
				response := rpcFrame{ID: id, Result: result}
				if err != nil {
					if !errors.As(err, &response.Error) {
						code := -32603
						var vendorFailure *HTTPError
						if errors.As(err, &vendorFailure) && vendorFailure.Status == http.StatusNotFound {
							code = -32002
						}
						response.Error = &rpcError{code, err.Error()}
					}
				}
				b.send(response)
			})
		}
	}
}

func (b *bridge) send(frame rpcFrame) {
	b.write.Lock()
	defer b.write.Unlock()
	frame.JSONRPC = "2.0"
	if err := b.output.Encode(frame); err != nil {
		b.cancel()
	}
}

func (b *bridge) update(id string, fields map[string]any) {
	b.send(rpcFrame{Method: "session/update", Params: map[string]any{"sessionId": id, "update": fields}})
}

type sessionInput struct {
	SessionID, CWD, ConfigID, Value, ModeID string
	MCPServers                              []mcpServer
	Prompt                                  []promptBlock
}

type promptBlock struct {
	Type, Text, Data, MIMEType string
}

var vendorID = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,255}$`)

func (b *bridge) handle(method string, params json.RawMessage) (any, error) {
	if method == "initialize" {
		return map[string]any{
			"protocolVersion": 1,
			"agentCapabilities": map[string]any{
				"loadSession": true, "mcpCapabilities": map[string]bool{"http": true, "sse": false},
				"promptCapabilities":  map[string]bool{"image": true, "embeddedContext": true},
				"sessionCapabilities": map[string]any{"fork": struct{}{}},
			},
			"authMethods": []string{},
			"agentInfo":   map[string]string{"name": "helico-codearts-bridge", "version": protocol.AppVersion},
		}, nil
	}
	var input sessionInput
	if json.Unmarshal(params, &input) != nil {
		return nil, invalid("invalid CodeArts session parameters")
	}
	switch method {
	case "session/new", "session/load", "session/fork":
		return b.open(method, input)
	}
	b.mu.Lock()
	state := b.sessions[input.SessionID]
	b.mu.Unlock()
	if state == nil {
		return nil, invalid("Session not found: " + input.SessionID)
	}
	switch method {
	case "session/set_config_option":
		b.mu.Lock()
		defer b.mu.Unlock()
		if err := state.change(input.ConfigID, input.Value); err != nil {
			return nil, err
		}
		return map[string]any{"configOptions": state.options()}, nil
	case "session/set_mode":
		b.mu.Lock()
		defer b.mu.Unlock()
		return struct{}{}, state.change("mode", input.ModeID)
	case "session/prompt":
		return b.prompt(state, input.Prompt)
	default:
		return nil, &rpcError{-32601, "Method not found: " + method}
	}
}

type sessionInfo struct{ ID, ParentID string }

func (b *bridge) open(method string, input sessionInput) (any, error) {
	if !filepath.IsAbs(input.CWD) {
		return nil, invalid("CodeArts requires an absolute session directory")
	}
	if method != "session/new" && !vendorID.MatchString(input.SessionID) {
		return nil, invalid("sessionId is required")
	}
	ctx, cancel := context.WithTimeout(b.ctx, startupTimeout)
	defer cancel()
	dir := input.CWD
	var info sessionInfo
	var err error
	switch method {
	case "session/new":
		err = b.vendor.Call(ctx, http.MethodPost, "/session", dir, struct{}{}, &info)
	case "session/load":
		err = b.vendor.Call(ctx, http.MethodGet, "/session/"+input.SessionID, dir, nil, &info)
	case "session/fork":
		err = b.vendor.Call(ctx, http.MethodPost, "/session/"+input.SessionID+"/fork", dir, struct{}{}, &info)
	}
	if err != nil {
		return nil, err
	}
	if !vendorID.MatchString(info.ID) || method == "session/load" && input.SessionID != info.ID {
		return nil, errors.New("CodeArts returned an invalid session ID")
	}
	state := &session{id: info.ID, cwd: dir}
	for _, server := range input.MCPServers {
		config, err := server.config()
		if err != nil {
			return nil, err
		}
		if err := b.vendor.Call(ctx, http.MethodPost, "/mcp", dir, map[string]any{"name": server.Name, "config": config}, nil); err != nil {
			return nil, err
		}
	}
	var history []vendorMessage
	if method != "session/new" {
		if err := b.vendor.Call(ctx, http.MethodGet, "/session/"+info.ID+"/message", dir, nil, &history); err != nil {
			return nil, err
		}
	}
	if err := b.configure(ctx, state, history); err != nil {
		return nil, err
	}
	_ = b.vendor.Call(ctx, http.MethodGet, "/command", dir, nil, &state.commands)
	state.skills = readSkills(b.skillDirs, state.commands)
	configOptions := state.options()
	b.mu.Lock()
	if existing := b.sessions[info.ID]; existing != nil && existing.turn != nil {
		b.mu.Unlock()
		return nil, invalid("CodeArts session is busy")
	}
	b.sessions[info.ID] = state
	for _, message := range history {
		b.replay(info.ID, message)
	}
	b.mu.Unlock()
	if len(state.commands) > 0 || len(state.skills) > 0 {
		commands := make([]map[string]string, 0, len(state.commands)+len(state.skills))
		for _, command := range state.commands {
			commands = append(commands, map[string]string{"name": command.Name, "description": command.Description})
		}
		for _, skill := range state.skills {
			commands = append(commands, map[string]string{"name": skill.name, "description": skill.description, "kind": "skill"})
		}
		b.update(state.id, map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": commands})
	}
	result := map[string]any{"configOptions": configOptions}
	if method != "session/load" {
		result["sessionId"] = info.ID
	}
	return result, nil
}

type mcpServer struct {
	Type, Name, Command, URL string
	Args                     []string
	Env, Headers             []nameValue
}

type nameValue struct{ Name, Value string }

func (server mcpServer) config() (map[string]any, error) {
	if server.Name == "" {
		return nil, invalid("CodeArts MCP server is missing its name")
	}
	switch {
	case server.Type == "http" || server.Type == "sse":
		if server.URL == "" {
			return nil, invalid("CodeArts MCP server is missing its URL")
		}
		headers := make(map[string]string, len(server.Headers))
		for _, pair := range server.Headers {
			headers[pair.Name] = pair.Value
		}
		return map[string]any{"type": "remote", "url": server.URL, "headers": headers}, nil
	case server.Command != "":
		env := make(map[string]string, len(server.Env))
		for _, pair := range server.Env {
			env[pair.Name] = pair.Value
		}
		return map[string]any{"type": "local", "command": append([]string{server.Command}, server.Args...), "environment": env}, nil
	default:
		return nil, invalid("CodeArts MCP server is missing its command")
	}
}

type optionValue struct {
	Value         string `json:"value"`
	Name          string `json:"name"`
	Description   string `json:"description,omitempty"`
	ContextWindow int    `json:"contextWindow,omitempty"`
	CostRate      string `json:"costRate,omitempty"`
}

type sessionModel struct {
	optionValue
	variants []optionValue
}

func (b *bridge) configure(ctx context.Context, state *session, history []vendorMessage) error {
	var providers ProviderList
	if err := b.vendor.Call(ctx, http.MethodGet, "/config/providers", state.cwd, nil, &providers); err != nil {
		return err
	}
	for _, provider := range providers.Providers {
		for _, field := range provider.Models {
			model := field.Value
			if provider.ID == "" || model.ID == "" {
				continue
			}
			value := optionValue{Value: provider.ID + "/" + model.ID, Name: model.DisplayName(),
				ContextWindow: model.Limit.Context, CostRate: model.Options.CreditRatioDisplay}
			entry := sessionModel{optionValue: value}
			for _, variant := range model.Variants {
				entry.variants = append(entry.variants, optionValue{Value: variant.Name, Name: variant.Name})
			}
			if len(entry.variants) > 0 && !optionExists(entry.variants, "default") {
				entry.variants = append(entry.variants, optionValue{Value: "default", Name: "default"})
			}
			state.models = append(state.models, entry)
		}
	}
	var agents []struct {
		Name, Mode, Description string
		Hidden                  bool
	}
	if err := b.vendor.Call(ctx, http.MethodGet, "/agent", state.cwd, nil, &agents); err != nil {
		return err
	}
	for _, agent := range agents {
		if agent.Name != "" && agent.Mode != "subagent" && !agent.Hidden {
			state.modes = append(state.modes, optionValue{Value: agent.Name, Name: agent.Name, Description: agent.Description})
		}
	}
	var config Configuration
	if err := b.vendor.Call(ctx, http.MethodGet, "/config", state.cwd, nil, &config); err != nil {
		return err
	}
	for i := len(history) - 1; i >= 0; i-- {
		info := history[i].Info
		if info.Role == "user" {
			state.model = info.Model.name()
			state.mode = info.Agent
			break
		}
	}
	if !state.hasModel(state.model) {
		choices := []string{config.Model}
		for _, entry := range providers.Default {
			choices = append(choices, entry.Name+"/"+entry.Value)
		}
		state.model = ""
		for _, choice := range choices {
			if state.hasModel(choice) {
				state.model = choice
				break
			}
		}
		if state.model == "" && len(state.models) > 0 {
			state.model = state.models[0].Value
		}
	}
	if !optionExists(state.modes, state.mode) {
		state.mode = ""
		for _, mode := range []string{config.DefaultAgent, "build"} {
			if optionExists(state.modes, mode) {
				state.mode = mode
				break
			}
		}
		if state.mode == "" && len(state.modes) > 0 {
			state.mode = state.modes[0].Value
		}
	}
	return nil
}

func (state *session) currentModel() sessionModel {
	for _, model := range state.models {
		if model.Value == state.model {
			return model
		}
	}
	return sessionModel{}
}

func (state *session) hasModel(id string) bool {
	return slices.ContainsFunc(state.models, func(model sessionModel) bool { return model.Value == id })
}

func optionExists(options []optionValue, id string) bool {
	return slices.ContainsFunc(options, func(option optionValue) bool { return option.Value == id })
}

func (state *session) change(option, value string) error {
	if state.turn != nil {
		return invalid("CodeArts session is busy")
	}
	switch option {
	case "model":
		if !state.hasModel(value) {
			return invalid("Unknown model: " + value)
		}
		state.model, state.variant = value, ""
	case "mode":
		if !optionExists(state.modes, value) {
			return invalid("Mode not found: " + value)
		}
		state.mode = value
	case "variant":
		if value != "default" && !optionExists(state.currentModel().variants, value) {
			return invalid("Unknown reasoning level: " + value)
		}
		state.variant = value
	default:
		return invalid("Unknown config option: " + option)
	}
	return nil
}

func (state *session) options() []map[string]any {
	models := make([]optionValue, 0, len(state.models))
	for _, model := range state.models {
		models = append(models, model.optionValue)
	}
	modeOptions := state.modes
	if modeOptions == nil {
		modeOptions = []optionValue{}
	}
	selectOption := func(id, name, category, value string, options []optionValue) map[string]any {
		return map[string]any{"id": id, "name": name, "category": category, "type": "select", "currentValue": value, "options": options}
	}
	options := []map[string]any{
		selectOption("model", "Model", "model", state.model, models),
		selectOption("mode", "Session Mode", "mode", state.mode, modeOptions),
	}
	if levels := state.currentModel().variants; len(levels) > 0 {
		value := state.variant
		if value == "" {
			value = "default"
		}
		options = append(options, selectOption("variant", "Reasoning", "thought_level", value, levels))
	}
	return options
}

type vendorCommand struct{ Name, Description, Template string }

var slashCommand = regexp.MustCompile(`(?:^|\n\n)/([^\s/][^\s]*)(?:[ \t]+([\s\S]*))?$`)

func (state *session) expand(text string) string {
	match := slashCommand.FindStringSubmatchIndex(text)
	if match == nil {
		return text
	}
	name := text[match[2]:match[3]]
	args := ""
	if match[4] >= 0 {
		args = strings.TrimSpace(text[match[4]:match[5]])
	}
	for _, command := range state.commands {
		if command.Name != name || command.Template == "" {
			continue
		}
		body := command.Template
		if strings.Contains(body, "$ARGUMENTS") {
			body = strings.ReplaceAll(body, "$ARGUMENTS", args)
		} else if args != "" {
			body += "\n\n" + args
		}
		return text[:match[2]-1] + body
	}
	for _, skill := range state.skills {
		if skill.name != name {
			continue
		}
		note := "请使用技能「" + skill.display + "」，说明在 " + skill.path
		if args != "" {
			note += "。" + args
		}
		return text[:match[2]-1] + note
	}
	return text
}

func (b *bridge) prompt(state *session, blocks []promptBlock) (any, error) {
	b.mu.Lock()
	if state.turn != nil {
		b.mu.Unlock()
		return nil, &rpcError{-32603, "CodeArts is still running this session’s previous message"}
	}
	turn := &activeTurn{idle: make(chan struct{}), submitted: make(chan struct{})}
	state.turn = turn
	model, mode, variant := state.currentModel(), state.mode, state.variant
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		state.turn = nil
		b.mu.Unlock()
	}()

	parts := make([]map[string]string, 0, len(blocks))
	for _, block := range blocks {
		switch {
		case block.Type == "text" && block.Text != "":
			parts = append(parts, map[string]string{"type": "text", "text": state.expand(block.Text)})
		case block.Type == "image" && block.Data != "" && block.MIMEType != "":
			parts = append(parts, map[string]string{"type": "file", "url": "data:" + block.MIMEType + ";base64," + block.Data, "filename": "image", "mime": block.MIMEType})
		}
	}
	payload := map[string]any{"parts": parts}
	if providerID, modelID, ok := strings.Cut(model.Value, "/"); ok {
		payload["model"] = map[string]string{"providerID": providerID, "modelID": modelID}
	}
	if mode != "" {
		payload["agent"] = mode
	}
	if variant != "" && variant != "default" {
		payload["variant"] = variant
	}
	err := b.vendor.Call(b.ctx, http.MethodPost, "/session/"+state.id+"/prompt_async", state.cwd, payload, nil)
	close(turn.submitted)
	if err != nil {
		return nil, err
	}
	select {
	case <-turn.idle:
	case <-b.ctx.Done():
		return nil, b.ctx.Err()
	}

	var messages []vendorMessage
	_ = b.vendor.Call(b.ctx, http.MethodGet, "/session/"+state.id+"/message", state.cwd, nil, &messages)
	b.mu.Lock()
	cancelled, failure := turn.cancelled, turn.failure
	b.mu.Unlock()
	result := map[string]any{"stopReason": "end_turn"}
	for i := len(messages) - 1; i >= 0; i-- {
		info := messages[i].Info
		if info.Role != "assistant" {
			continue
		}
		if info.Error != nil && info.Error.Name == "MessageAbortedError" {
			cancelled = true
		} else if failure == "" && info.Error != nil {
			failure = info.Error.Data.Message
		}
		if !cancelled && info.Tokens != nil {
			result["usage"] = b.usage(state.id, model.ContextWindow, *info.Tokens, messages)
		}
		break
	}
	if cancelled {
		return map[string]string{"stopReason": "cancelled"}, nil
	}
	if failure != "" {
		return nil, errors.New(failure)
	}
	return result, nil
}

func (b *bridge) abort(params json.RawMessage) {
	var input sessionInput
	if json.Unmarshal(params, &input) != nil {
		return
	}
	b.mu.Lock()
	state := b.sessions[input.SessionID]
	if state == nil || state.turn == nil || state.turn.cancelled {
		b.mu.Unlock()
		return
	}
	turn := state.turn
	turn.cancelled = true
	b.mu.Unlock()
	select {
	case <-turn.submitted:
	case <-b.ctx.Done():
		return
	}
	if err := b.vendor.Call(b.ctx, http.MethodPost, "/session/"+state.id+"/abort", state.cwd, struct{}{}, nil); err != nil {
		b.mu.Lock()
		turn.failure = fmt.Sprintf("CodeArts cancellation: %v", err)
		b.mu.Unlock()
	}
}
