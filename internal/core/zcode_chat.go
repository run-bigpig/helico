package core

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"

	"helico/internal/agents/acp"
	"helico/internal/agents/codex"
	"helico/internal/agents/jsonrpc"
	"helico/internal/protocol"
)

type zcodeChat struct {
	session, commandID, promptID string
	directories                  []string
	models                       []chatModel
	builtinMCP                   bool
	readOnly                     bool
	pendingPermission            string
	snapshot, read               bool
	sequence                     int64
	state                        zcodeState
	wire                         zcodeWireAssembler
}

type zcodeState struct {
	Revision *int64
	Config   *struct {
		Provider, Model, Mode, Thought string
		PlanEnabled                    bool
	}
	Control *struct {
		LastError json.RawMessage
	}
}

type zcodeRow struct {
	RowID                                      int64
	TurnID, SourceCommandID, Kind, State, Text string
	ToolCallID, ToolName, Status, InputText    string
	Input, Error                               json.RawMessage
	ActiveMs                                   *int64
	Output                                     *struct {
		Text    string
		Display *struct{ ServerName, ToolName string }
	}
}

func zcodeLoggedFrame(raw json.RawMessage) json.RawMessage {
	var frame jsonrpc.Frame
	if json.Unmarshal(raw, &frame) != nil || frame.Method != "" || frame.Error != nil {
		return raw
	}
	switch jsonrpc.ID(frame.ID) {
	case "zcode-create", "zcode-resume", "zcode-read":
		var result struct {
			Status string `json:"status,omitempty"`
			Result *struct {
				SessionID string `json:"sessionId"`
			} `json:"result,omitempty"`
			Session *struct {
				SessionID string `json:"sessionId"`
			} `json:"session,omitempty"`
			Settings      json.RawMessage `json:"settings,omitempty"`
			SlashCommands json.RawMessage `json:"slashCommands,omitempty"`
		}
		if json.Unmarshal(frame.Result, &result) != nil {
			return raw
		}
		frame.Result = encodeJSON(result)
	default:
		return raw
	}
	return encodeJSON(frame)
}

func (c *chatDriver) applyZCode(record chatRecord) []chatItem {
	var frame jsonrpc.Frame
	if json.Unmarshal(record.Frame, &frame) != nil {
		return nil
	}
	id := jsonrpc.ID(frame.ID)
	if record.Dir == "out" {
		return c.applyZCodeOutgoing(frame, record)
	}
	if record.Dir != "in" {
		return nil
	}
	if frame.Method == "v4/conversation/frame" {
		return c.applyZCodeTopic(c.zcode.wire.read(frame.Params), record.At)
	}
	if frame.Method != "" && id != "" {
		return c.zcodeAgentRequest(frame, record.At)
	}
	if frame.Method != "" || id == "" || c.requests[id] == "" {
		return nil
	}
	delete(c.requests, id)
	switch id {
	case "zcode-create":
		var result struct {
			Status  string
			Result  struct{ SessionID string }
			Session struct{ SessionID string }
		}
		if frame.Error == nil && json.Unmarshal(frame.Result, &result) == nil {
			if result.Status == "accepted" {
				c.zcode.session = result.Result.SessionID
			} else if result.Session.SessionID != "" {
				c.zcode.session = result.Session.SessionID
				c.readZCodeOptions(frame.Result)
			}
		}
	case "zcode-resume":
		if frame.Error == nil {
			c.threadID = c.zcode.session
			c.readZCodeOptions(frame.Result)
		}
	case "zcode-read":
		c.zcode.read = frame.Error == nil
		c.readZCodeOptions(frame.Result)
		return c.refreshOptions(record.At)
	default:
		if id == c.zcode.promptID {
			var result struct{ Status, Message, ReasonCode string }
			_ = json.Unmarshal(frame.Result, &result)
			if frame.Error != nil || result.Status == "rejected" || result.Status == "failed" || result.Status == "stale" {
				message := result.Message
				if frame.Error != nil {
					message = frame.Error.Message
				}
				if message == "" {
					message = result.ReasonCode
				}
				return c.finishTurn(codex.Event{}, "failed", optionalText(message), record.At)
			}
		}
	}
	return nil
}

func (c *chatDriver) readZCodeOptions(raw json.RawMessage) {
	if catalog := zcodeReadModels(raw); catalog != nil {
		c.zcode.read = true
		c.zcode.models = catalog.Models
		for _, model := range catalog.Models {
			if c.model == "" && model.IsDefault {
				c.model = model.ID
			}
		}
	}
}

func (c *chatDriver) applyZCodeOutgoing(frame jsonrpc.Frame, record chatRecord) []chatItem {
	id := jsonrpc.ID(frame.ID)
	if frame.Method == "" {
		delete(c.automatic, id)
		if pending := c.pending[id]; pending.ZCode {
			if pending.ZCodeQuestion {
				return c.resolveZCodeQuestion(id, frame.Result, record.At)
			}
			if pending.Plan {
				return c.resolveZCodePlan(id, frame.Result, record.At)
			}
			var result struct {
				Decision          string
				PermissionUpdates []json.RawMessage
			}
			_ = json.Unmarshal(frame.Result, &result)
			resolution := "denied"
			if result.Decision == "allow" {
				resolution = "allowed"
				if len(result.PermissionUpdates) != 0 {
					resolution = "allowedForSession"
				}
			}
			return []chatItem{c.resolveApproval(id, resolution, record.At)}
		}
		return nil
	}
	if id != "" {
		c.requests[id] = frame.Method
	}
	if frame.Method == "session/send" {
		var args struct{ Content string }
		if json.Unmarshal(frame.Params, &args) == nil {
			return c.openZCodeTurn(record, args.Content, "", id)
		}
		return nil
	}
	if frame.Method == "session/create" || frame.Method == "session/resume" {
		var args struct {
			SessionID             string
			AdditionalDirectories []string
			MCPServers            []acp.MCPServer
		}
		if json.Unmarshal(frame.Params, &args) == nil {
			c.zcode.directories = args.AdditionalDirectories
			c.zcode.builtinMCP = slices.ContainsFunc(args.MCPServers, func(server acp.MCPServer) bool {
				return server.Name == "helico" && server.Command != ""
			})
			if frame.Method == "session/resume" {
				c.zcode.session = args.SessionID
			}
		}
		return nil
	}
	if frame.Method != "v4/command" {
		return nil
	}
	var request struct {
		Type, CommandID string
		Payload         struct {
			Text                  string
			AdditionalDirectories []string
		}
	}
	if json.Unmarshal(frame.Params, &request) != nil {
		return nil
	}
	switch request.Type {
	case "createSession":
		c.zcode.directories = request.Payload.AdditionalDirectories
	case "sendText":
		return c.openZCodeTurn(record, request.Payload.Text, request.CommandID, id)
	}
	return nil
}

func (c *chatDriver) openZCodeTurn(record chatRecord, text, commandID, promptID string) []chatItem {
	c.turns++
	ref := record.Ref
	if ref == "" {
		ref = "zcode:" + strconv.Itoa(c.turns)
	}
	c.threadID, c.turnRef, c.turnID, c.assistant = c.zcode.session, ref, "", ""
	c.zcode.commandID, c.zcode.promptID = commandID, promptID
	c.dropQueued(ref)
	return []chatItem{c.recordUserMessage(chatQueued{Ref: ref, Text: text, Images: record.Images}, record.At, record.References)}
}

func (c *chatDriver) applyZCodeTopic(raw json.RawMessage, at int64) []chatItem {
	var topic struct {
		Topic   string
		ToSeq   int64
		Payload struct {
			Kind     string
			Snapshot struct {
				SessionID string
				zcodeState
			}
			Deltas []struct {
				Op, Append string
				RowID      int64
				Row        zcodeRow
				Patch      zcodeState
			}
		}
	}
	if json.Unmarshal(raw, &topic) != nil || c.zcode.session == "" || topic.Topic != "conversation/"+c.zcode.session {
		return nil
	}
	if topic.Payload.Kind == "snapshot" && topic.Payload.Snapshot.SessionID == c.zcode.session {
		c.zcode.snapshot, c.zcode.sequence = true, topic.ToSeq
		return c.applyZCodeState(topic.Payload.Snapshot.zcodeState, at)
	}
	if topic.Payload.Kind != "deltas" || topic.ToSeq <= c.zcode.sequence {
		return nil
	}
	c.zcode.sequence = topic.ToSeq
	var items []chatItem
	for _, delta := range topic.Payload.Deltas {
		switch delta.Op {
		case "state.updated":
			items = append(items, c.applyZCodeState(delta.Patch, at)...)
		case "row.appended", "row.upserted":
			items = append(items, c.applyZCodeRow(delta.Row, at)...)
		case "row.delta":
			id := "zcode-row:" + strconv.FormatInt(delta.RowID, 10)
			if old := c.items[id]; old != nil && old["streaming"] == true && c.turnRef != "" {
				item := maps.Clone(old)
				text, _ := old["text"].(string)
				item["text"] = protocol.ClipText(text+delta.Append, 200_000)
				items = append(items, c.put(id, at, item))
			}
		}
	}
	return items
}

func (c *chatDriver) applyZCodeState(update zcodeState, at int64) []chatItem {
	if update.Revision != nil {
		c.zcode.state.Revision = update.Revision
	}
	if update.Control != nil {
		c.zcode.state.Control = update.Control
	}
	if update.Config == nil {
		return nil
	}
	config := update.Config
	c.zcode.state.Config = config
	projected := c.projectedZCodePermission()
	if c.zcode.pendingPermission == "" || c.zcode.pendingPermission == projected {
		c.permission, c.zcode.pendingPermission = projected, ""
	}
	if config.Provider != "" && config.Model != "" {
		c.model = config.Provider + "/" + config.Model
	}
	c.effort = config.Thought
	return c.refreshOptions(at)
}

func (c *chatDriver) applyZCodeRow(row zcodeRow, at int64) []chatItem {
	if c.turnRef == "" {
		return nil
	}
	if row.Kind == "turnHeader" {
		if c.zcode.commandID != "" && row.SourceCommandID == c.zcode.commandID ||
			c.zcode.commandID == "" && c.turnID == "" && row.State == "running" {
			c.turnID = row.TurnID
		}
	}
	if c.turnID == "" || row.TurnID != c.turnID {
		return nil
	}
	switch row.Kind {
	case "turnHeader":
		status := ""
		switch row.State {
		case "completedSuccess":
			status = "completed"
		case "completedInterrupted", "completedStopped", "interrupted", "stopped", "cancelled":
			status = "interrupted"
		default:
			if strings.HasPrefix(row.State, "completed") || row.State == "failed" {
				status = "failed"
			}
		}
		if status == "" {
			return nil
		}
		var errorText *string
		if status == "failed" {
			errorText = optionalText("ZCode 回合失败")
			if control := c.zcode.state.Control; control != nil {
				var detail struct{ Message string }
				if json.Unmarshal(control.LastError, &detail) == nil && detail.Message != "" {
					errorText = optionalText(protocol.ClipText(detail.Message, 2000))
				}
			}
		}
		var event codex.Event
		event.Turn.DurationMs = row.ActiveMs
		return c.finishTurn(event, status, errorText, at)
	case "assistantText", "reasoning":
		id := "zcode-row:" + strconv.FormatInt(row.RowID, 10)
		kind := "reasoning"
		if row.Kind == "assistantText" {
			kind = "assistant"
		}
		text := protocol.ClipText(row.Text, 200_000)
		if previous := c.items[id]; kind == "assistant" && row.State != "streaming" && (previous == nil || previous["streaming"] == true) {
			c.assistant += text
		}
		return []chatItem{c.put(id, at, chatItem{"kind": kind, "text": text, "streaming": row.State == "streaming"})}
	case "toolCall":
		if row.ToolName == "AskUserQuestion" || row.ToolName == "ExitPlanMode" {
			return nil
		}
		name := row.ToolName
		if row.Output != nil && row.Output.Display != nil && row.Output.Display.ServerName != "" && row.Output.Display.ToolName != "" {
			name = row.Output.Display.ServerName + "." + row.Output.Display.ToolName
		}
		status := "running"
		switch row.Status {
		case "success":
			status = "done"
		case "error", "failed", "denied":
			status = "failed"
		case "aborted", "cancelled":
			status = "interrupted"
		}
		var output *string
		if row.Output != nil {
			output = optionalText(protocol.ClipText(row.Output.Text, 20_000))
		}
		input := row.InputText
		if len(row.Input) != 0 && string(row.Input) != "null" {
			input = string(row.Input)
		}
		return []chatItem{c.put("tool:"+row.ToolCallID, at, chatItem{"kind": "tool", "name": name, "title": row.ToolName,
			"status": status, "input": optionalText(protocol.ClipText(input, 20_000)), "output": output, "diffs": []chatDiff{}})}
	}
	return nil
}
