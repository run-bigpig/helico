package core

import (
	"encoding/json"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"helico/internal/agents/acp"
	"helico/internal/agents/codex"
	"helico/internal/agents/jsonrpc"
	"helico/internal/fileops"
	"helico/internal/protocol"
)

type acpChat struct {
	capabilities     acp.Capabilities
	config           []acp.Config
	requests         map[string]jsonrpc.Frame
	stream           string
	blocks           int
	cancelled        bool
	writes           map[string][]string
	began            int64
	sessionCost      *float64
	initialCost      *float64
	costReported     bool
	planFiles        map[string]string
	resolvedPlans    map[string]string
	planWrites       map[string]struct{ Path, Text string }
	cursorModels     []chatModel
	cursorPlanRef    string
	cursorChildren   map[string]*cursorChild
	cursorChildTools map[string]acpToolUpdate
	cursorWatch      *cursorTurnWatch
	cursorTimedOut   bool
	cursorCancelAt   int64
	cursorHandoff    string
}

type acpContent struct {
	Type, Text string
}

type acpToolUpdate struct {
	ToolCallID, Name, Kind, Title, Status string
	RawInput, RawOutput, Content          json.RawMessage
	Locations                             []struct {
		Path string
		Line *int
	}
	Meta struct {
		CodeBuddyToolName string                      `json:"codebuddy.ai/toolName"`
		CodeBuddyPlanPath string                      `json:"codebuddy.ai/planFilePath"`
		Cursor            struct{ ToolCallID string } `json:"cursor"`
	} `json:"_meta"`
}

type acpPermission struct {
	SessionID string
	ToolCall  acpToolUpdate
	Options   []struct{ OptionID, Kind, Name string }
}

var openCodeModes = map[string]string{
	"ask": "build", "acceptEdits": "helico-auto", "plan": "plan", "readOnly": "helico-readonly", "bypass": "helico-bypass",
}

func usesACP(agent string) bool {
	switch agent {
	case "opencode", "dsh", "codearts", "gemini", "kimi", "codebuddy", "antigravity", "cursor":
		return true
	default:
		return false
	}
}

func acpRequest(id, method string, params any) jsonrpc.Frame {
	frame := jsonrpc.Request(id, method, params)
	frame.JSONRPC = "2.0"
	return frame
}

func (c *chatDriver) applyACP(record chatRecord) (items []chatItem) {
	var frame jsonrpc.Frame
	if json.Unmarshal(record.Frame, &frame) != nil {
		return nil
	}
	id := string(frame.ID)
	if c.agent == "cursor" && record.Dir == "in" {
		firstFrame := c.observeCursorFrame(frame, record.At)
		defer func() { items = append(firstFrame, items...) }()
	}
	if record.Dir == "out" {
		if frame.Method == "" {
			if c.agent == "dsh" && id != "" && c.pending[dshLegacyKey(frame.ID)].DSHLegacy {
				return c.resolveDSHLegacyRequest(frame, record.At)
			}
			delete(c.automatic, id)
			if pending := c.pending[id]; pending.CursorMethod != "" {
				return c.resolveCursorRequest(frame, pending, record.At)
			}
			if pending, found := c.pending[id]; found && pending.ACP != nil {
				resolution := pending.ACP.resolution(frame.Result)
				var answers map[string][]string
				if pending.ACPQuestion && resolution == "allowed" {
					var result struct{ Outcome struct{ OptionID string } }
					_ = json.Unmarshal(frame.Result, &result)
					resolution = "answered"
					answers = map[string][]string{"question": {result.Outcome.OptionID}}
				}
				item := c.resolveApproval(id, resolution, record.At)
				if item != nil {
					if answers != nil {
						item["answers"] = answers
					}
					if pending.Plan && resolution == "allowed" {
						item["mode"] = "ask"
					}
					return []chatItem{item}
				}
			}
			return nil
		}
		if id != "" {
			c.acp.requests[id] = frame
		}
		switch frame.Method {
		case "session/cancel":
			c.acp.cancelled = true
			if c.agent == "cursor" {
				c.acp.cursorCancelAt = record.At
			}
			c.dropCursorPlan()
		case "session/prompt":
			var params struct{ Prompt []acpContent }
			if json.Unmarshal(frame.Params, &params) != nil {
				return nil
			}
			var text strings.Builder
			for _, part := range params.Prompt {
				if part.Type == "text" {
					text.WriteString(part.Text)
				}
			}
			c.turns++
			ref := record.Ref
			if ref == "" {
				ref = c.agent + ":" + strconv.Itoa(c.turns)
			}
			c.turnID, c.turnRef, c.assistant = jsonrpc.ID(frame.ID), ref, ""
			if c.agent == "cursor" {
				c.acp.cursorWatch = &cursorTurnWatch{ref: ref, promptAt: record.At}
				c.acp.cursorTimedOut = false
				c.acp.cursorCancelAt = 0
			}
			c.acp.stream, c.acp.blocks, c.acp.cancelled = "", 0, false
			c.acp.began, c.acp.initialCost, c.acp.costReported = record.At, c.acp.sessionCost, false
			clear(c.acp.writes)
			clear(c.acp.planWrites)
			clear(c.acp.cursorChildren)
			clear(c.acp.cursorChildTools)
			c.dropQueued(ref)
			if ref == c.acp.cursorPlanRef {
				c.acp.cursorPlanRef = ""
			}
			if c.agent == "dsh" && strings.HasPrefix(ref, dshJobNoticePrefix) {
				return []chatItem{c.put(ref, record.At, chatItem{"kind": "notice", "level": "info", "text": text.String()})}
			}
			return []chatItem{c.recordUserMessage(chatQueued{Ref: ref, Text: text.String(), Images: record.Images}, record.At, record.References)}
		}
		return nil
	}
	switch {
	case record.Dir != "in":
		return nil
	case frame.Method != "" && id != "":
		if c.agent == "dsh" && (frame.Method == "_helico/question" || frame.Method == "_helico/plan") {
			return c.applyDSHLegacyRequest(frame, record.At)
		}
		return c.acpAgentRequest(frame, record.At)
	case frame.Method == "session/update":
		return c.acpUpdate(frame.Params, record.At)
	case frame.Method != "" || id == "":
		return nil
	}
	request, found := c.acp.requests[id]
	if !found {
		return nil
	}
	delete(c.acp.requests, id)
	if request.Method == "session/prompt" {
		var result struct{ StopReason string }
		_ = json.Unmarshal(frame.Result, &result)
		var failure *string
		state := "completed"
		switch {
		case c.acp.cancelled || c.acp.cursorTimedOut || result.StopReason == "cancelled":
			state = "interrupted"
		case frame.Error != nil:
			state, failure = "failed", optionalText(frame.Error.Message)
		case result.StopReason == "refusal":
			state, failure = "failed", optionalText("Agent 拒绝了请求")
		}
		duration := max(0, record.At-c.acp.began)
		event := codex.Event{}
		event.Turn.DurationMs = &duration
		var retryRef, providerDetail string
		if c.agent == "cursor" {
			retryRef = c.turnRef
			if item, summary, detail := c.peelCursorProviderError(record.At); summary != "" {
				if state == "completed" {
					state, failure = "failed", &summary
				}
				if item != nil {
					items = append(items, item)
				}
				providerDetail = detail
			}
			items = append(items, c.endCursorWatch(record.At)...)
			if state == "interrupted" {
				items = append(items, c.interruptCursorChildren(record.At)...)
			}
		}
		if state != "completed" {
			c.dropCursorPlan()
		}
		turn := c.finishTurn(event, state, failure, record.At)
		if len(turn) > 0 {
			c.acpMetering(turn[len(turn)-1], frame.Result)
		}
		items = append(items, turn...)
		if providerDetail != "" {
			items = append(items, c.put("cursor-provider:"+retryRef, record.At, chatItem{
				"kind": "notice", "level": "warning", "text": providerDetail,
				"action": &chatRetryAction{Kind: "retryTurn", UserItemID: "u:" + retryRef},
			}))
		}
		return items
	}
	if frame.Error != nil {
		return nil
	}
	switch request.Method {
	case "initialize":
		c.acp.capabilities, _ = acp.ReadCapabilities(frame.Result)
	case "cursor/list_available_models":
		c.acp.cursorModels = cursorModelList(frame.Result)
		return c.refreshOptions(record.At)
	case "session/new", "session/load", "session/resume", "session/fork":
		session, err := acp.ReadSession(frame.Result)
		if err != nil {
			return nil
		}
		if session.ID == "" && (request.Method == "session/load" || request.Method == "session/resume") {
			var input acp.SessionParams
			_ = json.Unmarshal(request.Params, &input)
			session.ID = input.SessionID
		}
		c.threadID = session.ID
		if request.Method == "session/new" {
			c.acp.sessionCost = new(float64)
		}
		c.setACPConfig(session.Config)
		return c.refreshOptions(record.At)
	case "session/set_config_option", "session/set_mode", "session/set_model":
		if session, err := acp.ReadSession(frame.Result); err == nil && session.ConfigSent {
			c.setACPConfig(session.Config)
		} else {
			var change struct{ ConfigID, Value, ModeID, ModelID string }
			_ = json.Unmarshal(request.Params, &change)
			for i := range c.acp.config {
				config := &c.acp.config[i]
				switch {
				case change.ConfigID != "" && config.ID == change.ConfigID:
					config.CurrentValue = change.Value
				case change.ModeID != "" && config.Category == "mode":
					config.CurrentValue = change.ModeID
				case change.ModelID != "" && config.Category == "model":
					config.CurrentValue = change.ModelID
				}
			}
			c.setACPConfig(c.acp.config)
		}
		return c.refreshOptions(record.At)
	}
	return nil
}

func (c *chatDriver) setACPConfig(config []acp.Config) {
	c.acp.config = config
	c.model, c.effort = "", ""
	if c.agent != "dsh" {
		c.permission = ""
	} else if c.permission == "" {
		c.permission = c.dshModes()[0]
	}
	for _, option := range config {
		switch option.Category {
		case "mode":
			if c.agent == "dsh" {
				continue
			}
			for name, mode := range acpVendorModes(c.agent) {
				if mode == option.CurrentValue {
					c.permission = name
					break
				}
			}
		case "model":
			c.model = option.CurrentValue
		case "thought_level":
			c.effort = option.CurrentValue
		}
	}
}

func (a *acpChat) optionsState(c *chatDriver, state chatItem) {
	models := []chatModel{}
	modes := []string{}
	efforts := []string{}
	for _, option := range a.config {
		if option.Category == "thought_level" {
			for _, level := range option.Values {
				efforts = append(efforts, level.Value)
			}
		}
	}
	for _, option := range a.config {
		switch option.Category {
		case "mode":
			for _, mode := range c.offeredModes {
				if slices.ContainsFunc(option.Values, func(value acp.Value) bool { return value.Value == acpVendorModes(c.agent)[mode] }) {
					modes = append(modes, mode)
				}
			}
		case "model":
			for _, item := range option.Values {
				model := chatModel{ID: item.Value, Label: item.Name, Description: item.Description, Efforts: []string{}}
				if item.Value == c.model {
					model.Efforts = efforts
				}
				if model.Label == "" {
					model.Label = model.ID
				}
				models = append(models, model)
			}
		}
	}
	if len(a.cursorModels) > 0 {
		models = a.cursorModels
	}
	state["permissionModes"], state["models"] = modes, models
	if c.agent == "dsh" {
		state["permissionModes"] = c.dshModes()
	}
}

func (c *chatDriver) acpUpdate(raw json.RawMessage, at int64) []chatItem {
	var frame struct {
		SessionID string
		Update    struct {
			SessionUpdate string
			acpToolUpdate
			CurrentModeID, SubagentSessionID string
			ConfigOptions                    json.RawMessage
			Used, Size                       *int64
			Cost                             *struct {
				Amount   float64
				Currency string
			}
			AvailableCommands []struct {
				Name, Description, Kind string
				Input                   *struct{ Hint string }
			}
			Entries []struct{ Content, Status string }
		}
	}
	if json.Unmarshal(raw, &frame) != nil {
		return nil
	}
	update := frame.Update
	if c.threadID != "" && c.threadID != frame.SessionID {
		return c.updateCursorChild(frame.SessionID, update.SessionUpdate, update.SubagentSessionID, update.acpToolUpdate, at)
	}
	switch update.SessionUpdate {
	case "subagent_spawned":
		if c.agent == "cursor" {
			c.spawnCursorChild(update.SubagentSessionID, update.Meta.Cursor.ToolCallID)
		}
	case "subagent_state_update":
		return c.reportCursorChild(c.acp.cursorChildren[update.SubagentSessionID], false, at)
	case "usage_update":
		if update.Cost != nil && update.Cost.Currency == "USD" && update.Cost.Amount >= 0 {
			c.acp.sessionCost = &update.Cost.Amount
			c.acp.costReported = c.turnRef != ""
		}
		if update.Used != nil && update.Size != nil && *update.Used >= 0 && *update.Size > 0 {
			state := c.optionsState(at)
			state["context"] = map[string]int64{"used": *update.Used, "window": *update.Size}
			return []chatItem{c.put("state", at, state)}
		}
		return nil
	case "available_commands_update":
		commands := []map[string]any{}
		for _, command := range update.AvailableCommands {
			kind := "command"
			if command.Kind == "skill" {
				kind = "skill"
			}
			var hint *string
			if command.Input != nil {
				hint = optionalText(command.Input.Hint)
			}
			commands = append(commands, map[string]any{"name": command.Name, "description": command.Description, "argumentHint": hint, "kind": kind})
		}
		state := c.optionsState(at)
		state["commands"] = commands
		return []chatItem{c.put("state", at, state)}
	case "config_option_update":
		c.setACPConfig(acp.ReadConfig(update.ConfigOptions))
		return c.refreshOptions(at)
	case "current_mode_update":
		return c.acpModeChanged(update.CurrentModeID, at)
	case "agent_message_chunk":
		if c.agent == "gemini" {
			var part acpContent
			if json.Unmarshal(update.Content, &part) == nil && part.Type == "text" {
				mode, _ := strings.CutPrefix(strings.TrimSpace(part.Text), "[MODE_UPDATE] ")
				for _, vendorMode := range geminiModes {
					if mode == vendorMode {
						return c.acpModeChanged(mode, at)
					}
				}
			}
		}
	}
	if c.turnRef == "" {
		return nil
	}
	switch update.SessionUpdate {
	case "plan":
		todos := []map[string]any{}
		for _, entry := range update.Entries {
			status := entry.Status
			if status != "in_progress" && status != "completed" {
				status = "pending"
			}
			todos = append(todos, map[string]any{"content": entry.Content, "status": status, "activeForm": nil})
		}
		state := c.optionsState(at)
		state["todos"] = todos
		return []chatItem{c.put("todos:"+c.turnRef, at, chatItem{"kind": "todos", "todos": todos}), c.put("state", at, state)}
	case "agent_message_chunk", "agent_thought_chunk":
		var part acpContent
		if json.Unmarshal(update.Content, &part) != nil || part.Type != "text" {
			return nil
		}
		kind := "reasoning"
		if update.SessionUpdate == "agent_message_chunk" {
			kind = "assistant"
			c.assistant += part.Text
		}
		if previous := c.items[c.acp.stream]; previous != nil && previous["kind"] == kind {
			prior, _ := previous["text"].(string)
			return []chatItem{c.put(c.acp.stream, at, chatItem{"kind": kind, "text": prior + part.Text, "streaming": true})}
		}
		items := c.closeACPStream(at)
		c.acp.blocks++
		c.acp.stream = kind + ":" + c.turnRef + ":" + strconv.Itoa(c.acp.blocks)
		return append(items, c.put(c.acp.stream, at, chatItem{"kind": kind, "text": part.Text, "streaming": true}))
	case "tool_call", "tool_call_update":
		if update.ToolCallID != "" {
			if c.agent == "gemini" {
				update.acpToolUpdate = geminiTool(update.acpToolUpdate)
			}
			if c.agent == "kimi" {
				update.acpToolUpdate = acpToolFromTitle(update.acpToolUpdate)
			}
			if c.agent == "codebuddy" {
				update.acpToolUpdate = codeBuddyTool(update.acpToolUpdate)
			}
			if c.agent == "antigravity" {
				update.acpToolUpdate = antigravityTool(update.acpToolUpdate)
			}
			if c.agent == "cursor" {
				update.acpToolUpdate = cursorTool(update.acpToolUpdate)
			}
			if c.agent == "codearts" && update.SessionUpdate == "tool_call" {
				update.Name = codeArtsToolName(update.Title)
			}
			if c.agent == "dsh" && update.SessionUpdate == "tool_call" && update.Kind == "other" {
				update.Name = update.Title
				if tool, ok := strings.CutPrefix(update.Name, "mcp__helico__"); ok {
					update.Name = "helico_" + tool
				}
				if tool, ok := strings.CutPrefix(update.Name, "mcp__helico_interaction__"); ok {
					update.Name = tool
				}
				switch update.Name {
				case "read", "read_image":
					update.Kind = "read"
				case "glob", "grep":
					update.Kind = "search"
				case "write", "edit":
					update.Kind = "edit"
				case "bash", "pwsh":
					update.Kind = "execute"
				}
				var fields map[string]json.RawMessage
				var path string
				if json.Unmarshal(update.RawInput, &fields) == nil && json.Unmarshal(fields["file_path"], &path) == nil && path != "" {
					fields["path"] = fields["file_path"]
					delete(fields, "file_path")
					update.RawInput = encodeJSON(fields)
				}
			}
			return append(c.closeACPStream(at), c.acpTool(update.acpToolUpdate, at))
		}
	}
	return nil
}

func (c *chatDriver) acpModeChanged(mode string, at int64) []chatItem {
	for i := range c.acp.config {
		if c.acp.config[i].Category == "mode" {
			c.acp.config[i].CurrentValue = mode
		}
	}
	c.setACPConfig(c.acp.config)
	return c.refreshOptions(at)
}

func (c *chatDriver) acpMetering(turn chatItem, raw json.RawMessage) {
	var reply struct {
		Usage *struct {
			InputTokens, OutputTokens       *int64
			ThoughtTokens, CachedReadTokens *int64
			CachedWriteTokens               *int64
		}
	}
	_ = json.Unmarshal(raw, &reply)
	var cost *float64
	if c.providerModels == nil && c.acp.costReported && c.acp.sessionCost != nil && c.acp.initialCost != nil {
		delta := max(0, math.Round((*c.acp.sessionCost-*c.acp.initialCost)*1e6)/1e6)
		cost = &delta
	}
	usage := reply.Usage
	models := []map[string]any{}
	if usage != nil && usage.InputTokens != nil && usage.OutputTokens != nil && *usage.InputTokens >= 0 && *usage.OutputTokens >= 0 {
		value := func(token *int64) int64 {
			if token != nil {
				return max(0, *token)
			}
			return 0
		}
		input := *usage.InputTokens
		if c.agent != "gemini" {
			input += value(usage.CachedReadTokens) + value(usage.CachedWriteTokens)
		}
		output := *usage.OutputTokens + value(usage.ThoughtTokens)
		turn["usage"] = map[string]int64{"input": input, "output": output}
		models = append(models, map[string]any{"model": optionalText(c.model), "input": input, "output": output,
			"cacheRead": usage.CachedReadTokens, "cacheWrite": usage.CachedWriteTokens, "cacheWrite1h": nil, "costUsd": cost})
	}
	if len(models) > 0 || cost != nil && *cost > 0 {
		turn["metering"] = map[string]any{"models": models, "calls": nil, "callsEstimated": false, "reportedCostUsd": cost}
	}
}

func (c *chatDriver) closeACPStream(at int64) []chatItem {
	items := []chatItem{}
	if old := c.items[c.acp.stream]; old != nil {
		item := maps.Clone(old)
		item["streaming"] = false
		items = append(items, c.put(c.acp.stream, at, item))
	}
	c.acp.stream = ""
	return items
}

func (update acpToolUpdate) toolName() string {
	switch update.Name {
	case "", "shell", "bash", "pwsh", "edit", "write", "patch", "read", "read_image", "grep", "glob", "webfetch":
	default:
		if tool, builtin := strings.CutPrefix(update.Name, "helico_"); builtin {
			return "helico." + tool
		}
		if tool, builtin := strings.CutPrefix(update.Name, "helico."); builtin {
			return "helico." + tool
		}
		return update.Name
	}
	switch update.Kind {
	case "execute":
		return "commandExecution"
	case "edit", "delete", "move":
		return "fileChange"
	case "":
		return "tool"
	default:
		return update.Kind
	}
}

func (c *chatDriver) acpTool(update acpToolUpdate, at int64) chatItem {
	id := "tool:" + update.ToolCallID
	item := maps.Clone(c.items[id])
	if item == nil {
		item = chatItem{"kind": "tool", "name": update.toolName(), "title": update.Title, "input": nil, "output": nil, "status": "running", "diffs": []chatDiff{}}
	}
	oldInput, oldOutput := item["input"], item["output"]
	if update.Name != "" || update.Kind != "" && item["name"] == "tool" {
		item["name"] = update.toolName()
	}
	if update.Title != "" {
		item["title"] = update.Title
	}
	if len(update.RawInput) != 0 {
		var input struct{ Command, Path string }
		_ = json.Unmarshal(update.RawInput, &input)
		if input.Command != "" && item["name"] == "commandExecution" {
			item["input"], item["title"] = protocol.ClipText(input.Command, 20_000), protocol.ClipText(input.Command, 500)
		} else {
			item["input"] = protocol.ClipText(string(update.RawInput), 20_000)
			if c.agent == "dsh" && input.Path != "" {
				item["title"] = protocol.ClipText(input.Path, 500)
			}
		}
	}
	if len(update.RawOutput) != 0 {
		var output string
		if json.Unmarshal(update.RawOutput, &output) != nil {
			output = string(update.RawOutput)
		}
		item["output"] = protocol.ClipText(output, 20_000)
	} else if len(update.Content) != 0 {
		var blocks []struct {
			Type    string
			Content acpContent
		}
		if json.Unmarshal(update.Content, &blocks) == nil {
			output := []string{}
			for _, block := range blocks {
				if block.Type == "content" && block.Content.Type == "text" {
					output = append(output, block.Content.Text)
				}
			}
			if len(output) > 0 {
				item["output"] = protocol.ClipText(strings.Join(output, "\n"), 20_000)
			}
		}
	}
	if update.Status == "completed" {
		item["status"] = "done"
		if c.agent == "dsh" && item["name"] == "commandExecution" {
			output, _ := item["output"].(string)
			line, _, _ := strings.Cut(output, "\n")
			if value, ok := strings.CutPrefix(line, "Exit code "); ok {
				if code, err := strconv.Atoi(value); err == nil {
					status := "completed"
					if code != 0 {
						status, item["status"] = "failed", "failed"
					}
					item["execution"] = map[string]any{"status": status, "exitCode": code}
				}
			}
		}
		if c.agent == "dsh" && item["name"] == "fileChange" {
			input, _ := item["input"].(string)
			var fields map[string]json.RawMessage
			if json.Unmarshal([]byte(input), &fields) == nil {
				if fields["file_path"] == nil {
					fields["file_path"] = fields["path"]
				}
				switch {
				case fields["old_string"] != nil:
					item["diffs"] = claudeInputDiffs("Edit", fields)
				case fields["content"] != nil:
					item["diffs"] = claudeInputDiffs("Write", fields)
				}
			}
		}
	} else if update.Status == "failed" {
		item["status"] = "failed"
	}
	if c.agent == "codearts" || c.agent == "gemini" || c.agent == "kimi" || c.agent == "codebuddy" || c.agent == "cursor" {
		c.applyACPToolContent(item, update)
	}
	if c.agent == "cursor" && item["name"] == "Task" {
		applyCursorTask(item, update, oldInput, oldOutput)
	}
	if paths := update.writtenPaths(); len(paths) > 0 {
		c.acp.writes[update.ToolCallID] = paths
	}
	return c.put(id, at, item)
}

func (update acpToolUpdate) writtenPaths() []string {
	var content []struct{ Type, Path string }
	_ = json.Unmarshal(update.Content, &content)
	var paths []string
	for _, entry := range content {
		if entry.Type == "diff" {
			paths = append(paths, entry.Path)
		}
	}
	if !slices.Contains([]string{"edit", "delete", "move"}, update.Kind) && len(paths) == 0 {
		return nil
	}
	for _, location := range update.Locations {
		paths = append(paths, location.Path)
	}
	var input struct {
		Path, FilePath string
		FilePathSnake  string `json:"file_path"`
	}
	_ = json.Unmarshal(update.RawInput, &input)
	return append(paths, input.Path, input.FilePath, input.FilePathSnake)
}

func (c *chatDriver) acpAgentRequest(frame jsonrpc.Frame, at int64) []chatItem {
	id := string(frame.ID)
	if c.automatic[id].ID != nil || c.pending[id].ID != nil {
		return nil
	}
	if c.agent == "cursor" && slices.Contains([]string{cursorQuestionMethod, cursorPlanMethod, "cursor/task"}, frame.Method) {
		return c.cursorRequest(frame, at)
	}
	reply := jsonrpc.Frame{JSONRPC: "2.0", ID: frame.ID}
	var request acpPermission
	switch {
	case frame.Method != "session/request_permission":
		reply.Error = &jsonrpc.Error{Code: -32601, Message: "helico does not handle this ACP request"}
	case json.Unmarshal(frame.Params, &request) != nil || len(request.Options) == 0:
		reply.Error = &jsonrpc.Error{Code: -32602, Message: "invalid ACP permission request"}
	case c.turnRef == "" || request.SessionID != "" && request.SessionID != c.threadID && c.acp.cursorChildren[request.SessionID] == nil:
		reply.Result = acpPermissionOutcome("")
	case c.agent == "dsh" && (c.permission == "readOnly" || c.permission == "plan"):
		// A resumed vendor session can retain an older approval policy.
		reply.Result = acpPermissionOutcome(request.option("deny", ""))
	default:
		tool := request.ToolCall
		planText := ""
		if c.agent == "gemini" {
			tool = geminiTool(tool)
			if path, found := strings.CutPrefix(tool.Title, geminiPlanTitle); found {
				planText = c.acpPlanText(path)
				if planText == "" {
					planText = "计划文件：" + path
				}
			}
		}
		if c.agent == "antigravity" {
			tool = antigravityTool(tool)
		}
		if c.agent == "cursor" {
			tool = cursorTool(tool)
		}
		if c.agent == "codebuddy" {
			tool = codeBuddyTool(tool)
			if path := tool.Meta.CodeBuddyPlanPath; tool.Meta.CodeBuddyToolName == "ExitPlanMode" && path != "" {
				planText = c.acpPlanText(path)
				if planText == "" {
					planText = "计划文件：" + path
				}
			}
		}
		if c.agent == "kimi" {
			tool = acpToolFromTitle(tool)
			text := kimiApprovalText(tool)
			if tool.Title == "AskUserQuestion" && text != "" {
				options := []protocol.DSHQuestionOption{}
				for _, option := range request.Options {
					if option.Kind == "allow_once" {
						options = append(options, protocol.DSHQuestionOption{ID: option.OptionID, Label: option.Name})
					}
				}
				c.pending[id] = chatApproval{ID: frame.ID, ACP: &request, ACPQuestion: true}
				return []chatItem{c.put("q:"+id, at, chatItem{"kind": "question", "requestId": id,
					"questions": []protocol.DSHQuestion{{ID: "question", Question: text, Options: options}},
					"answers":   nil, "resolution": nil})}
			}
			if tool.Title == "ExitPlanMode" {
				for _, option := range request.Options {
					if strings.HasPrefix(option.OptionID, "plan_") {
						planText = text
						break
					}
				}
			}
		}
		name, title := tool.toolName(), strings.Trim(tool.Title, "`")
		var toolItemID *string
		detail := optionalText(protocol.ClipText(string(tool.RawInput), 20_000))
		if tool.ToolCallID != "" {
			toolItemID = optionalText("tool:" + tool.ToolCallID)
			if existing := c.items[*toolItemID]; existing != nil {
				name, _ = existing["name"].(string)
				if title == "" {
					title, _ = existing["title"].(string)
				}
			}
		}
		if title == "" {
			title = name
		}
		if c.agent == "cursor" {
			name, title, detail = c.cursorApprovalText(request.SessionID, tool, name, title)
		}
		choices := []map[string]any{}
		for _, option := range request.Options {
			decision := acpDecision(option.Kind)
			if option.OptionID == "" || decision == "" {
				continue
			}
			choices = append(choices, map[string]any{"id": option.OptionID, "label": option.Name, "decision": decision, "grants": []any{}})
		}
		item := chatItem{"kind": "approval", "requestId": id, "tool": name, "title": title, "toolItemId": toolItemID,
			"detail": detail, "resolution": nil,
			"choices": choices, "decisions": []string{"allow", "allowForSession", "deny"}}
		if planText != "" {
			item["tool"], item["detail"], item["runModes"] = "ExitPlanMode", planText, []string{"ask"}
		}
		if path := c.acpReferenceWrite(tool); path != "" {
			reply.Result = acpPermissionOutcome(request.option("deny", ""))
			item["resolution"], item["detail"] = "denied", "参考项目只读，已拒绝修改 "+path
			c.automatic[id] = reply
		} else {
			c.pending[id] = chatApproval{ID: frame.ID, ACP: &request, Plan: planText != ""}
		}
		return []chatItem{c.put("a:"+id, at, item)}
	}
	c.automatic[id] = reply
	return nil
}

func (c *chatDriver) acpReferenceWrite(tool acpToolUpdate) string {
	paths := append(tool.writtenPaths(), c.acp.writes[tool.ToolCallID]...)
	for _, path := range paths {
		if path == "" {
			continue
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(c.cwd, path)
		}
		resolved, _ := filepath.EvalSymlinks(path)
		for _, root := range c.references {
			_, direct := withinDirectory(root, path)
			_, linked := withinDirectory(root, resolved)
			if direct || fileops.SameDirectory(root, path) || resolved != "" && (linked || fileops.SameDirectory(root, resolved)) ||
				pathRelativeToCheckout(root, path) != "" {
				return path
			}
		}
	}
	return ""
}

func acpDecision(kind string) string {
	switch kind {
	case "allow_once":
		return "allow"
	case "allow_always":
		return "allowForSession"
	case "reject_once", "reject_always":
		return "deny"
	}
	return ""
}

func (request acpPermission) option(decision, choice string) string {
	for _, option := range request.Options {
		offered := acpDecision(option.Kind)
		matches := offered == decision || decision == "allow" && choice != "" && offered == "allowForSession"
		if (choice == "" || option.OptionID == choice) && matches {
			return option.OptionID
		}
	}
	return ""
}

func acpPermissionOutcome(option string) json.RawMessage {
	outcome := map[string]string{"outcome": "cancelled"}
	if option != "" {
		outcome["outcome"], outcome["optionId"] = "selected", option
	}
	return encodeJSON(map[string]any{"outcome": outcome})
}

func (request acpPermission) resolution(raw json.RawMessage) string {
	var result struct {
		Outcome struct{ Outcome, OptionID string }
	}
	_ = json.Unmarshal(raw, &result)
	for _, option := range request.Options {
		if option.OptionID == result.Outcome.OptionID {
			switch acpDecision(option.Kind) {
			case "allow":
				return "allowed"
			case "allowForSession":
				return "allowedForSession"
			case "deny":
				return "denied"
			}
		}
	}
	return "cancelled"
}
