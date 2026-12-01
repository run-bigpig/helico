package core

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"

	"helico/internal/agents/claude"
	"helico/internal/agents/codex"
	"helico/internal/agents/jsonrpc"
)

type claudeChat struct {
	initialized          bool
	suggestionsRequested bool
	suggestionsPaused    bool
	suggestionPauses     int
	suggested            string
	models               []claude.Model
	commands             []claude.Command
	streamID             string
	blockCounts          map[string]int
	unanswered           map[string]bool // Value reports whether the request needs a tool denial.
	options              map[string]claude.Permission
	output               int
	background           map[string]claudeBackground
	stops                map[string]string
	reported             []string
	resumedBy            string
	resumes              int
	stopping             bool
	checklist            claudeChecklist
	refused              *claude.RateLimit
}

func supportedChatAgent(agent string) bool {
	return agent == "codex" || agent == "claude" || agent == "zcode" || agent == "pi" || usesACP(agent)
}

func newChatDriver(agent, stageID string) *chatDriver {
	c := newCodexChat(stageID)
	if agent == "claude" {
		c.agent = agent
		c.claude = &claudeChat{
			blockCounts: make(map[string]int),
			unanswered:  make(map[string]bool),
			options:     make(map[string]claude.Permission),
			background:  make(map[string]claudeBackground),
			stops:       make(map[string]string),
			checklist:   claudeChecklist{todos: make(map[string]claudeTodo), calls: make(map[string]claudeTaskCall)},
		}
	} else if usesACP(agent) {
		c.agent = agent
		c.acp = &acpChat{requests: make(map[string]jsonrpc.Frame), writes: make(map[string][]string)}
	} else if agent == "zcode" {
		c.agent = agent
		c.zcode = &zcodeChat{models: []chatModel{}}
	} else if agent == "pi" {
		c.agent = agent
		c.pi = &piChat{models: []chatModel{}}
	}
	return c
}

var claudeModes = map[string]string{
	"ask": "default", "acceptEdits": "acceptEdits", "plan": "plan", "auto": "auto", "bypass": "bypassPermissions",
}

func claudeModeName(mode string) string {
	switch mode {
	case "default", "manual":
		return "ask"
	case "bypassPermissions":
		return "bypass"
	default:
		return mode
	}
}

func supportsChatMode(agent, mode string) bool {
	if agent == "pi" {
		return mode == "ask" || mode == "acceptEdits" || mode == "plan" || mode == "readOnly" || mode == "bypass"
	}
	if agent == "zcode" {
		return zcodeModes[mode] != ""
	}
	if agent == "codearts" {
		return mode == "ask"
	}
	if agent == "gemini" {
		return geminiModes[mode] != ""
	}
	if agent == "kimi" {
		return kimiModes[mode] != ""
	}
	if agent == "antigravity" {
		return antigravityModes[mode] != ""
	}
	if agent == "cursor" {
		return cursorModes[mode] != ""
	}
	if agent == "opencode" {
		return openCodeModes[mode] != ""
	}
	if agent == "claude" || agent == "codebuddy" {
		return claudeModes[mode] != ""
	}
	_, valid := codexModes[mode]
	return valid
}

func chatPermissionModes(agent string, planOnly, readOnly, allowBypass bool) []string {
	if agent == "pi" {
		if planOnly {
			return []string{"plan"}
		}
		if readOnly {
			return []string{"readOnly"}
		}
		modes := []string{"ask", "acceptEdits", "plan", "readOnly"}
		if allowBypass {
			modes = append(modes, "bypass")
		}
		return modes
	}
	if agent == "zcode" {
		if planOnly {
			return []string{"plan"}
		}
		if readOnly {
			return []string{"readOnly"}
		}
		modes := []string{"ask", "acceptEdits", "plan", "auto", "readOnly"}
		if allowBypass {
			modes = append(modes, "bypass")
		}
		return modes
	}
	if agent == "cursor" {
		switch {
		case planOnly:
			return []string{"plan"}
		case readOnly:
			return []string{"readOnly"}
		default:
			return []string{"ask", "plan", "readOnly"}
		}
	}
	if agent == "antigravity" {
		if allowBypass {
			return []string{"ask", "acceptEdits", "bypass"}
		}
		return []string{"ask", "acceptEdits"}
	}
	if agent == "gemini" || agent == "kimi" || agent == "codebuddy" {
		if planOnly || readOnly {
			return []string{"plan"}
		}
		modes := []string{"ask", "acceptEdits", "plan"}
		if agent == "kimi" {
			modes = []string{"ask", "plan", "auto"}
		} else if agent == "codebuddy" {
			modes = append(modes, "auto")
		}
		if allowBypass {
			modes = append(modes, "bypass")
		}
		return modes
	}
	if agent == "codearts" && !planOnly && !readOnly {
		return []string{"ask"}
	}
	if agent == "opencode" || agent == "dsh" || agent == "codearts" {
		switch {
		case planOnly:
			return []string{"plan"}
		case readOnly:
			return []string{"readOnly"}
		case allowBypass:
			return []string{"ask", "acceptEdits", "plan", "readOnly", "bypass"}
		default:
			return []string{"ask", "acceptEdits", "plan", "readOnly"}
		}
	}
	if agent != "claude" {
		return codexPermissionModes(planOnly, readOnly, allowBypass)
	}
	switch {
	case planOnly:
		return []string{"plan"}
	case readOnly:
		return []string{"ask"}
	case allowBypass:
		return []string{"ask", "acceptEdits", "plan", "bypass"}
	default:
		return []string{"ask", "acceptEdits", "plan"}
	}
}

func (c *chatDriver) claudeOptionsState(state chatItem) {
	driver := c.claude
	reported := c.model
	var defaultModel string
	for _, model := range driver.models {
		if model.ID == "default" {
			defaultModel = model.Resolved
		}
	}
	if reported == "" || reported == "default" {
		reported = defaultModel
	}
	models := []chatModel{}
	current, billing := reported, reported
	var active *claude.Model
	for _, model := range driver.models {
		if model.ID == "" || model.ID == "default" {
			continue
		}
		if model.ID == reported || (active == nil || active.ID != reported) && model.Resolved == reported {
			match := model
			active = &match
		}
		label := model.Label
		if label == "" {
			label = model.ID
		}
		models = append(models, chatModel{
			ID: model.ID, Label: label, Description: model.Description, Efforts: append([]string{}, model.Efforts...),
			IsDefault: defaultModel != "" && defaultModel == model.Resolved, AutoMode: model.Auto,
		})
	}
	if active == nil && strings.HasSuffix(reported, "[1m]") {
		base := strings.TrimSuffix(reported, "[1m]")
		for _, model := range driver.models {
			if model.ID != "default" && (model.ID == base || model.Resolved == base) {
				model.ID += "[1m]"
				model.Label += " (1M)"
				active = &model
				// Append the variant when the active window was not in the CLI picker.
				models = append(models, chatModel{
					ID: model.ID, Label: model.Label, Description: model.Description, Efforts: append([]string{}, model.Efforts...),
					AutoMode: model.Auto, Unlisted: true,
				})
				break
			}
		}
	}
	modes := c.offeredModes
	if modes == nil {
		modes = chatPermissionModes("claude", false, false, false)
	}
	if active != nil {
		current = active.ID
		if active.Resolved != "" {
			billing = active.Resolved
		}
		if len(modes) > 1 && active.Auto {
			index := len(modes)
			if modes[index-1] == "bypass" {
				index--
			}
			modes = slices.Insert(slices.Clone(modes), index, "auto")
		}
	}
	commands := []map[string]any{}
	for _, row := range driver.commands {
		if row.Name != "" && !strings.HasPrefix(row.Name, "__") {
			commands = append(commands, map[string]any{
				"name": row.Name, "description": row.Description, "argumentHint": optionalText(row.Argument),
			})
		}
	}
	state["model"], state["billingModel"], state["models"] = optionalText(current), optionalText(billing), models
	state["permissionModes"], state["commands"] = modes, commands
}

func (c *chatDriver) applyClaude(record chatRecord) []chatItem {
	if record.Dir == "launch" {
		c.model, _ = record.Item["model"].(string)
		c.permission, _ = record.Item["permissionMode"].(string)
		c.threadID, _ = record.Item["providerSessionId"].(string)
		c.effort = record.Effort
		return nil
	}
	var frame claude.Frame
	if json.Unmarshal(record.Frame, &frame) != nil {
		return nil
	}
	if record.Dir == "out" {
		return c.claudeSent(frame, record)
	}
	if record.Dir != "in" || c.threadID != "" && frame.SessionID != "" && frame.SessionID != c.threadID {
		return nil
	}
	switch frame.Type {
	case "control_response":
		return c.claudeResponded(frame.Response, record.At)
	case "control_request":
		return c.claudeAsked(frame.ID, frame.Request, record.At)
	case "control_cancel_request":
		if item := c.resolveApproval(frame.ID, "cancelled", record.At); item != nil {
			return []chatItem{item}
		}
	case "system":
		return c.claudeSystem(frame, record.At)
	case "stream_event":
		return c.claudeStream(frame, record.At)
	case "assistant":
		return c.claudeAssistant(frame, record.At)
	case "user":
		return c.claudeToolResults(frame, record.At)
	case "rate_limit_event":
		if frame.RateLimit != nil && frame.RateLimit.Status == "rejected" {
			c.claude.refused = frame.RateLimit
		}
	case "result":
		return c.claudeFinishTurn(frame, record.At, parseClaudeMetering(record.Frame, optionalText(c.model)))
	case "prompt_suggestion":
		if frame.Suggestion != nil && c.turnRef == "" && c.claude.suggestionsRequested && !c.claude.suggestionsPaused {
			c.claude.suggested = strings.TrimSpace(*frame.Suggestion)
		}
	}
	return nil
}

func (c *chatDriver) claudeSent(frame claude.Frame, record chatRecord) []chatItem {
	switch frame.Type {
	case "user":
		var message string
		if record.Ref == "" || json.Unmarshal(frame.Message.Content, &message) != nil {
			return nil
		}
		c.claude.suggested = ""
		steering := c.turnRef != ""
		if !steering {
			c.turnRef, c.turnID, c.assistant = record.Ref, "", ""
			c.lastTurn, c.claude.output = "", 0
			c.claude.resumedBy = ""
			c.turns++
		}
		c.dropQueued(record.Ref)
		item := c.recordUserMessage(chatQueued{Ref: record.Ref, Text: message, Images: record.Images}, record.At, record.References)
		if steering {
			item["steer"] = true
		}
		return []chatItem{item}
	case "control_request":
		switch frame.Request.Subtype {
		case "initialize":
			c.claude.suggestionsRequested = frame.Request.PromptSuggestions
		case "set_prompt_suggestions_paused":
			c.claude.suggestionPauses++
			c.claude.suggestionsPaused = frame.Request.Paused
			if frame.Request.Paused {
				c.claude.suggested = ""
			}
		case "set_permission_mode", "set_model", "apply_flag_settings":
			c.claude.options[frame.ID] = frame.Request
		case "stop_task":
			c.claude.stops[frame.ID] = frame.Request.TaskID
		case "interrupt":
			c.claude.stopping = c.turnRef != ""
		}
	case "control_response":
		delete(c.claude.unanswered, frame.Response.ID)
		return c.claudeResolved(frame.Response, record.At)
	}
	return nil
}

func (c *chatDriver) claudeResponded(response claude.Response, at int64) []chatItem {
	if _, found := c.claude.stops[response.ID]; found && response.Subtype != "success" {
		delete(c.claude.stops, response.ID)
		return []chatItem{c.put("background-stop:"+response.ID, at, chatItem{
			"kind": "notice", "level": "warning", "text": "没能停止后台任务：" + response.Error,
		})}
	}
	if change, found := c.claude.options[response.ID]; found {
		delete(c.claude.options, response.ID)
		if response.Subtype != "success" {
			return []chatItem{c.put("option:"+response.ID, at, chatItem{
				"kind": "notice", "level": "warning", "text": "没能切换：" + response.Error,
			})}
		}
		var option, value string
		switch change.Subtype {
		case "set_permission_mode":
			option, value = "permissionMode", claudeModeName(change.Mode)
		case "set_model":
			option, value = "model", change.Model
		case "apply_flag_settings":
			option, value = "effort", change.Settings.EffortLevel
		}
		return c.apply(chatRecord{Dir: "option", At: at, Option: option, Value: value})
	}
	if response.Subtype != "success" {
		return nil
	}
	switch response.ID {
	case "helico-init":
		c.claude.initialized = true
		var init claude.Initialization
		if json.Unmarshal(response.Body, &init) == nil {
			c.claude.models, c.claude.commands = init.Models, init.Commands
			if init.Permission != "" && len(c.offeredModes) != 1 {
				c.permission = claudeModeName(init.Permission)
			}
		}
	case "helico-settings":
		var settings claude.Settings
		if json.Unmarshal(response.Body, &settings) == nil {
			if c.model == "" {
				c.model = settings.Applied.Model
			}
			if c.effort == "" {
				c.effort = settings.Applied.Effort
				if c.effort == "" {
					c.effort = settings.Effective.EffortLevel
				}
			}
		}
	default:
		return nil
	}
	return c.refreshOptions(at)
}

func (c *chatDriver) claudeStream(frame claude.Frame, at int64) []chatItem {
	if frame.ParentTool != "" || c.turnRef == "" {
		return nil
	}
	event := frame.Event
	if event.Type == "message_start" {
		c.claude.streamID = event.Message.ID
		return nil
	}
	if c.claude.streamID == "" {
		return nil
	}
	id := claudeBlockID(c.claude.streamID, event.Index)
	kind, text := "assistant", ""
	switch {
	case event.Type == "content_block_start" && event.Block.Type == "text":
		text = event.Block.Text
	case event.Type == "content_block_delta" && event.Delta.Type == "text_delta":
		text, _ = c.items[id]["text"].(string)
		text += event.Delta.Text
	case event.Type == "content_block_delta" && event.Delta.Type == "thinking_delta" && event.Delta.Thinking != "":
		kind = "reasoning"
		text, _ = c.items[id]["text"].(string)
		text += event.Delta.Thinking
	default:
		return nil
	}
	return []chatItem{c.put(id, at, chatItem{"kind": kind, "text": text, "streaming": true})}
}

func claudeBlockID(message string, index int) string {
	return "c:" + message + ":" + strconv.Itoa(index)
}

func (c *chatDriver) claudeAssistant(frame claude.Frame, at int64) []chatItem {
	if frame.ParentTool != "" || frame.Message.ID == "" {
		return nil
	}
	if frame.UUID != "" && c.turnRef != "" {
		c.turnID = frame.UUID
	}
	var blocks []claude.Block
	_ = json.Unmarshal(frame.Message.Content, &blocks)
	var items []chatItem
	for _, block := range blocks {
		index := c.claude.blockCounts[frame.Message.ID]
		c.claude.blockCounts[frame.Message.ID] = index + 1
		id := claudeBlockID(frame.Message.ID, index)
		switch block.Type {
		case "text":
			items = append(items, c.put(id, at, chatItem{"kind": "assistant", "text": block.Text, "streaming": false}))
			if c.turnRef != "" && strings.TrimSpace(block.Text) != "" {
				c.assistant = block.Text
			}
		case "thinking":
			if block.Thinking != "" || c.items[id] != nil {
				items = append(items, c.put(id, at, chatItem{"kind": "reasoning", "text": block.Thinking, "streaming": false}))
			}
		case "tool_use", "server_tool_use":
			if hidden, checklist := c.claudeChecklistCall(block, at); hidden {
				items = append(items, checklist...)
			} else if item := c.claudeTool(block, at); item != nil {
				items = append(items, item)
			}
		}
	}
	if usage := frame.Message.Usage; usage != nil && c.ready() {
		c.claude.output += usage.Output
		state := c.optionsState(at)
		contextWindow := any(nil)
		if info, ok := state["context"].(map[string]any); ok {
			contextWindow = info["window"]
		}
		state["context"] = map[string]any{"used": usage.TotalInput(), "window": contextWindow}
		state["turnUsage"] = map[string]int{"input": usage.TotalInput(), "output": c.claude.output}
		items = append(items, c.put("state", at, state))
	}
	return items
}

func (c *chatDriver) claudeFinishTurn(frame claude.Frame, at int64, metering *usageMetering) []chatItem {
	status := "completed"
	var failure *string
	switch {
	case strings.HasPrefix(frame.Terminal, "aborted"):
		status = "interrupted"
	case frame.Failed || frame.Subtype != "" && frame.Subtype != "success":
		status = "failed"
		for _, message := range []string{frame.Result, strings.Join(frame.Errors, "\n"), frame.Subtype} {
			if failure = optionalText(message); failure != nil {
				break
			}
		}
	}
	var items []chatItem
	if c.turnRef != "" {
		resumed := strings.HasPrefix(c.turnRef, "resume-") && c.claude.resumedBy != ""
		unseen := resumed && status == "completed" && c.assistant == "" && frame.NumTurns != nil && *frame.NumTurns == 0
		if !unseen && c.assistant == "" && status == "completed" && strings.TrimSpace(frame.Result) != "" {
			c.assistant = frame.Result
			items = append(items, c.put("result:"+c.turnRef, at, chatItem{"kind": "assistant", "text": frame.Result, "streaming": false}))
		}
		var event codex.Event
		event.Turn.DurationMs = frame.Duration
		if unseen {
			c.turnRef, c.turnID, c.assistant = "", "", ""
		} else {
			ref := c.turnRef
			finished := c.finishTurn(event, status, failure, at)
			turn := finished[len(finished)-1]
			if resumed {
				turn["resumed"], turn["resumedBy"] = true, c.claude.resumedBy
			}
			if frame.Usage != nil {
				turn["usage"] = map[string]int{"input": frame.Usage.TotalInput(), "output": frame.Usage.Output}
			}
			if metering != nil {
				turn["metering"] = metering
			}
			items = append(items, finished...)
			if status == "failed" {
				limited, resetsAt := false, (*int64)(nil)
				if failure != nil {
					limited, resetsAt = claudeLimitMessage(*failure)
				}
				if refused := c.claude.refused; refused != nil {
					limited = true
					if reported := parseUsageResetTime(refused.ResetsAt); reported != nil {
						resetsAt = reported
					}
				}
				if limited {
					items = append(items, c.put("limit:"+ref, at, chatItem{"kind": "usageLimit", "message": failure, "resetsAt": resetsAt}))
				}
			}
		}
	}
	c.claude.refused = nil
	clear(c.claude.blockCounts)
	c.claude.streamID, c.claude.resumedBy = "", ""
	c.claude.stopping = false
	if c.ready() {
		state := c.optionsState(at)
		if info, ok := state["context"].(map[string]any); ok {
			billing, _ := state["billingModel"].(*string)
			model := c.model
			if billing != nil {
				model = *billing
			}
			if window := frame.ModelUsage[strings.TrimSuffix(model, "[1m]")].ContextWindow; window > 0 {
				context := maps.Clone(info)
				context["window"] = window
				state["context"] = context
			}
		}
		state["turnUsage"] = nil
		state["activity"] = c.claudeWaiting()
		items = append(items, c.put("state", at, state))
	}
	return items
}
