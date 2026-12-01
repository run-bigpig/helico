package core

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"

	"helico/internal/agents/codex"
	"helico/internal/protocol"
)

type piChat struct {
	stateRead, modelsRead, interrupted bool
	acceptsImages, managedTools        bool
	planTurn                           bool
	sessionFile, promptID, failure     string
	planText                           string
	models                             []chatModel
	messageIndex                       int
	began                              int64
}

type piFrame struct {
	ID      string          `json:"id,omitempty"`
	Type    string          `json:"type"`
	Command string          `json:"command,omitempty"`
	Success bool            `json:"success"`
	Aborted bool            `json:"aborted,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
	Error   string          `json:"error,omitempty"`
}

type piSessionState struct {
	Model         piCatalogModel `json:"model"`
	ThinkingLevel string         `json:"thinkingLevel"`
	SessionFile   string         `json:"sessionFile"`
	MessageCount  int            `json:"messageCount"`
}

type piModelList struct {
	Models []piCatalogModel `json:"models"`
}

// Retain session and model metadata while keeping provider configuration out of the replay log.
func piLoggedFrame(raw json.RawMessage) json.RawMessage {
	var frame piFrame
	if json.Unmarshal(raw, &frame) != nil {
		return raw
	}
	if frame.Type != "response" || !frame.Success {
		if bytes.Contains(raw, []byte(`"image"`)) {
			var value map[string]any
			if json.Unmarshal(raw, &value) == nil && stripPiImageBytes(value) {
				return encodeJSON(value)
			}
		}
		return raw
	}
	var data any
	switch frame.Command {
	case "get_state":
		data = new(piSessionState)
	case "get_available_models":
		data = new(piModelList)
	case "set_model":
		data = new(piCatalogModel)
	default:
		return raw
	}
	if json.Unmarshal(frame.Data, data) == nil {
		frame.Data = encodeJSON(data)
	} else {
		frame.Data = nil
	}
	return encodeJSON(frame)
}

func stripPiImageBytes(value any) bool {
	changed := false
	switch node := value.(type) {
	case map[string]any:
		if node["type"] == "image" && node["mimeType"] != nil {
			if _, exists := node["data"]; exists {
				delete(node, "data")
				return true
			}
		}
		for _, field := range node {
			changed = stripPiImageBytes(field) || changed
		}
	case []any:
		for _, child := range node {
			changed = stripPiImageBytes(child) || changed
		}
	}
	return changed
}

func (c *chatDriver) applyPi(record chatRecord) []chatItem {
	var frame piFrame
	if json.Unmarshal(record.Frame, &frame) != nil {
		return nil
	}
	if record.Dir == "out" {
		switch frame.Type {
		case "prompt":
			var prompt struct{ Message, PermissionMode string }
			if json.Unmarshal(record.Frame, &prompt) != nil {
				return nil
			}
			c.turns++
			ref := record.Ref
			if ref == "" {
				ref = "pi:" + strconv.Itoa(c.turns)
			}
			mode := prompt.PermissionMode
			if mode == "" {
				mode = c.permission
			}
			items := c.applyTurnMode(mode, record.At)
			c.turnRef, c.assistant, c.pi.planText = ref, "", ""
			c.pi.planTurn = mode == "plan" && prompt.Message != savedTaskPlanNote
			c.pi.promptID, c.pi.failure, c.pi.messageIndex, c.pi.began = frame.ID, "", 0, record.At
			c.pi.interrupted = false
			c.dropQueued(ref)
			return append(items, c.recordUserMessage(chatQueued{Ref: ref, Text: prompt.Message, Images: record.Images}, record.At, record.References))
		case "abort":
			c.pi.interrupted = true
		}
		return nil
	}
	if record.Dir != "in" {
		return nil
	}
	if frame.Type == "response" {
		return c.applyPiResponse(frame, record.At)
	}
	if c.turnRef == "" {
		return nil
	}
	switch frame.Type {
	case "message_start":
		var event struct{ Message struct{ Role string } }
		if json.Unmarshal(record.Frame, &event) == nil && event.Message.Role == "assistant" {
			c.pi.messageIndex++
		}
	case "message_update":
		return c.applyPiDelta(record.Frame, record.At)
	case "message_end":
		return c.applyPiMessageEnd(record.Frame, record.At)
	case "tool_execution_start", "tool_execution_update", "tool_execution_end":
		return c.applyPiTool(frame.Type, record.Frame, record.At)
	case "agent_settled":
		status := "completed"
		var failure *string
		if c.pi.interrupted || frame.Aborted {
			status = "interrupted"
		} else if c.pi.failure != "" {
			status, failure = "failed", optionalText(c.pi.failure)
		}
		id := "plan:" + c.turnRef
		items := c.finishPiTurn(status, failure, record.At)
		if status == "completed" && c.pi.planTurn && strings.TrimSpace(c.pi.planText) != "" {
			c.pending[id] = chatApproval{Plan: true}
			items = append(items, c.put("a:"+id, record.At, chatItem{
				"kind": "approval", "requestId": id, "tool": "plan", "title": "计划", "detail": c.pi.planText,
				"toolItemId": nil, "decisions": []string{"allow", "allowForSession", "deny"}, "resolution": nil,
			}))
		}
		return items
	}
	return nil
}

func (c *chatDriver) applyPiResponse(frame piFrame, at int64) []chatItem {
	if frame.Command == "prompt" && frame.ID == c.pi.promptID && c.turnRef != "" {
		var result struct{ Disposition string }
		_ = json.Unmarshal(frame.Data, &result)
		if !frame.Success {
			return c.finishPiTurn("failed", optionalText(protocol.ClipText(frame.Error, 2000)), at)
		}
		if result.Disposition == "handled" {
			return c.finishPiTurn("completed", nil, at)
		}
		return nil
	}
	if !frame.Success {
		return nil
	}
	switch frame.Command {
	case "get_state":
		var state piSessionState
		if json.Unmarshal(frame.Data, &state) != nil {
			return nil
		}
		c.pi.stateRead = true
		c.pi.sessionFile = state.SessionFile
		if state.MessageCount > 0 {
			c.threadID = state.SessionFile
		}
		c.model, c.effort = piModelID(state.Model), state.ThinkingLevel
		c.pi.acceptsImages = slices.Contains(state.Model.Input, "image")
	case "get_available_models":
		provider, model, _ := strings.Cut(c.model, "/")
		catalog := piReadModels(frame.Data, piCatalogModel{Provider: provider, ID: model})
		c.pi.modelsRead = true
		if catalog != nil {
			c.pi.models = catalog.Models
		}
	default:
		return nil
	}
	return c.refreshOptions(at)
}

func (c *chatDriver) finishPiTurn(status string, failure *string, at int64) []chatItem {
	var event codex.Event
	event.Turn.DurationMs = new(max(int64(0), at-c.pi.began))
	return c.finishTurn(event, status, failure, at)
}

func (c *chatDriver) piBlockID(kind string, index int) string {
	return kind + ":" + c.turnRef + ":" + strconv.Itoa(c.pi.messageIndex) + ":" + strconv.Itoa(index)
}

func (c *chatDriver) applyPiDelta(raw json.RawMessage, at int64) []chatItem {
	var event struct {
		AssistantMessageEvent struct {
			Type, Delta  string
			ContentIndex int
		}
	}
	if json.Unmarshal(raw, &event) != nil {
		return nil
	}
	update := event.AssistantMessageEvent
	kind := "assistant"
	switch update.Type {
	case "text_delta":
	case "thinking_delta":
		kind = "reasoning"
	default:
		return nil
	}
	id := c.piBlockID(kind, update.ContentIndex)
	previous, _ := c.items[id]["text"].(string)
	return []chatItem{c.put(id, at, chatItem{"kind": kind, "text": protocol.ClipText(previous+update.Delta, 200_000), "streaming": true})}
}

func (c *chatDriver) applyPiMessageEnd(raw json.RawMessage, at int64) []chatItem {
	var event struct {
		Message struct {
			Role, StopReason, ErrorMessage string
			Content                        json.RawMessage
		}
	}
	if json.Unmarshal(raw, &event) != nil {
		return nil
	}
	message := event.Message
	if message.Role == "user" {
		c.threadID = c.pi.sessionFile
	}
	if message.Role != "assistant" {
		return nil
	}
	if message.StopReason == "error" {
		c.pi.failure = protocol.ClipText(message.ErrorMessage, 2000)
		if c.pi.failure == "" {
			c.pi.failure = "Pi 请求失败"
		}
	}
	var items []chatItem
	var reply string
	type contentBlock struct{ Type, Text, Thinking string }
	var blocks []contentBlock
	if json.Unmarshal(message.Content, &blocks) != nil {
		var text string
		if json.Unmarshal(message.Content, &text) == nil {
			blocks = []contentBlock{{Type: "text", Text: text}}
		}
	}
	for index, block := range blocks {
		var kind, value string
		switch block.Type {
		case "text":
			kind, value = "assistant", protocol.ClipText(block.Text, 200_000)
			c.assistant = protocol.ClipText(c.assistant+value, 200_000)
			reply = protocol.ClipText(reply+value, 200_000)
		case "thinking":
			kind, value = "reasoning", protocol.ClipText(block.Thinking, 200_000)
		default:
			continue
		}
		id := c.piBlockID(kind, index)
		if value != "" || c.items[id] != nil {
			items = append(items, c.put(id, at, chatItem{"kind": kind, "text": value, "streaming": false}))
		}
	}
	if strings.TrimSpace(reply) != "" {
		c.pi.planText = reply
	}
	return items
}

func (c *chatDriver) applyPiTool(event string, raw json.RawMessage, at int64) []chatItem {
	var data struct {
		ToolCallID, ToolName  string
		Args                  json.RawMessage
		IsError               bool
		Result, PartialResult struct {
			Content []struct{ Type, Text string }
		}
	}
	if json.Unmarshal(raw, &data) != nil || data.ToolCallID == "" {
		return nil
	}
	id := "tool:" + data.ToolCallID
	item := maps.Clone(c.items[id])
	if item == nil {
		item = chatItem{"kind": "tool", "name": data.ToolName, "title": data.ToolName,
			"input": optionalText(protocol.ClipText(string(data.Args), 20_000)), "status": "running", "diffs": []chatDiff{}}
	}
	content := data.PartialResult.Content
	if event == "tool_execution_end" {
		content = data.Result.Content
		item["status"] = "done"
		if data.IsError {
			item["status"] = "failed"
		}
	}
	var output string
	for _, block := range content {
		if block.Type == "text" {
			if output != "" {
				output += "\n"
			}
			output = protocol.ClipText(output+block.Text, 20_000)
		}
	}
	if output != "" {
		item["output"] = output
	}
	return []chatItem{c.put(id, at, item)}
}
