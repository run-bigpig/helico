package codearts

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"helico/internal/protocol"
)

type vendorMessage struct {
	Info  messageInfo
	Parts []vendorPart
}

type messageInfo struct {
	ID, Role, SessionID, Agent string
	Model                      modelReference
	Cost                       float64
	Tokens                     *vendorTokens
	Error                      *struct {
		Name string
		Data struct{ Message string }
	}
}

type modelReference struct{ ProviderID, ModelID string }

func (model modelReference) name() string {
	if model.ProviderID == "" || model.ModelID == "" {
		return ""
	}
	return model.ProviderID + "/" + model.ModelID
}

type vendorTokens struct {
	Input, Output, Reasoning int64
	Cache                    struct{ Read, Write int64 }
}

type vendorPart struct {
	ID, SessionID, MessageID, Type, Text, CallID, Tool string
	Synthetic, Ignored                                 bool
	State                                              *struct {
		Status, Title, Error string
		Input, Metadata      map[string]any
		Output               json.RawMessage
	}
}

type partState struct {
	kind, role string
	hidden     bool
}

func (b *bridge) usage(id string, contextWindow int, tokens vendorTokens, messages []vendorMessage) map[string]int64 {
	if contextWindow > 0 {
		var cost float64
		for _, message := range messages {
			if message.Info.Role == "assistant" {
				cost += message.Info.Cost
			}
		}
		b.update(id, map[string]any{"sessionUpdate": "usage_update", "used": tokens.Input + tokens.Cache.Read,
			"size": contextWindow, "cost": map[string]any{"amount": cost, "currency": "USD"}})
	}
	usage := map[string]int64{
		"inputTokens": tokens.Input, "outputTokens": tokens.Output,
		"totalTokens": tokens.Input + tokens.Output + tokens.Reasoning + tokens.Cache.Read + tokens.Cache.Write,
	}
	for name, count := range map[string]int64{"thoughtTokens": tokens.Reasoning, "cachedReadTokens": tokens.Cache.Read, "cachedWriteTokens": tokens.Cache.Write} {
		if count != 0 {
			usage[name] = count
		}
	}
	return usage
}

func (b *bridge) event(raw json.RawMessage) {
	var event struct {
		Directory string
		Payload   struct {
			Type       string
			Properties json.RawMessage
		}
	}
	if json.Unmarshal(raw, &event) != nil {
		return
	}
	payload := event.Payload.Properties
	switch event.Payload.Type {
	case "session.created", "session.updated":
		var change struct{ Info sessionInfo }
		if json.Unmarshal(payload, &change) == nil && change.Info.ID != "" && change.Info.ParentID != "" {
			b.mu.Lock()
			b.parents[change.Info.ID] = change.Info.ParentID
			b.mu.Unlock()
		}
	case "message.updated":
		var change struct{ Info messageInfo }
		if json.Unmarshal(payload, &change) == nil && change.Info.ID != "" {
			b.mu.Lock()
			b.roles[change.Info.ID] = change.Info.Role
			b.mu.Unlock()
		}
	case "message.part.updated":
		var change struct{ Part vendorPart }
		if json.Unmarshal(payload, &change) != nil || change.Part.ID == "" {
			return
		}
		part := change.Part
		b.mu.Lock()
		b.parts[part.ID] = partState{kind: part.Type, role: b.roles[part.MessageID], hidden: part.Synthetic || part.Ignored}
		b.mu.Unlock()
		if part.Type == "tool" {
			if owner := b.owner(part.SessionID, event.Directory); owner != nil {
				b.mu.Lock()
				b.tool(owner.id, part)
				b.mu.Unlock()
			}
		}
	case "message.part.delta":
		var update struct{ SessionID, MessageID, PartID, Field, Delta string }
		if json.Unmarshal(payload, &update) != nil || update.Field != "text" || update.Delta == "" {
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		state := b.sessions[update.SessionID]
		if state == nil || state.turn == nil {
			return
		}
		part := b.parts[update.PartID]
		role := part.role
		if role == "" {
			role = b.roles[update.MessageID]
		}
		if part.hidden || role != "" && role != "assistant" {
			return
		}
		switch part.kind {
		case "reasoning":
			b.text(state.id, update.MessageID, "agent_thought_chunk", update.Delta)
		case "text", "":
			b.text(state.id, update.MessageID, "agent_message_chunk", update.Delta)
		}
	case "session.status", "session.idle", "session.error":
		var status struct {
			SessionID string
			Status    struct{ Type string }
			Error     *struct {
				Name string
				Data struct{ Message string }
			}
		}
		if json.Unmarshal(payload, &status) != nil {
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		state := b.sessions[status.SessionID]
		if state == nil || state.turn == nil {
			return
		}
		turn := state.turn
		if event.Payload.Type == "session.error" && status.Error != nil && status.Error.Name != "MessageAbortedError" {
			turn.failure = status.Error.Data.Message
			if turn.failure == "" {
				turn.failure = status.Error.Name
			}
		}
		if event.Payload.Type == "session.idle" || status.Status.Type == "idle" {
			select {
			case <-turn.idle:
			default:
				close(turn.idle)
			}
		}
	case "permission.asked":
		var permission permissionRequest
		if json.Unmarshal(payload, &permission) == nil && vendorID.MatchString(permission.ID) {
			if owner := b.owner(permission.SessionID, event.Directory); owner != nil {
				b.queuePermission(owner, permission)
			}
		}
	case "question.asked":
		var question struct{ ID string }
		if json.Unmarshal(payload, &question) == nil && vendorID.MatchString(question.ID) {
			_ = b.vendor.Call(b.ctx, http.MethodPost, "/question/"+question.ID+"/reject", event.Directory, nil, nil)
		}
	}
}

func (b *bridge) owner(id, dir string) *session {
	if !vendorID.MatchString(id) {
		return nil
	}
	seen := make(map[string]bool)
	for current := id; current != "" && !seen[current]; {
		seen[current] = true
		b.mu.Lock()
		state, parent := b.sessions[current], b.parents[current]
		b.mu.Unlock()
		if state != nil {
			return state
		}
		if parent == "" && dir != "" {
			var info sessionInfo
			if b.vendor.Call(b.ctx, http.MethodGet, "/session/"+current, dir, nil, &info) != nil || !vendorID.MatchString(info.ParentID) {
				return nil
			}
			parent = info.ParentID
			b.mu.Lock()
			b.parents[current] = parent
			b.mu.Unlock()
		}
		current = parent
	}
	return nil
}

func (b *bridge) replay(sessionID string, message vendorMessage) {
	for _, part := range message.Parts {
		switch {
		case part.Type == "tool":
			b.tool(sessionID, part)
		case part.Text == "" || part.Synthetic || part.Ignored:
		case part.Type == "reasoning" && message.Info.Role == "assistant":
			b.text(sessionID, message.Info.ID, "agent_thought_chunk", part.Text)
		case part.Type == "text" && message.Info.Role == "assistant":
			b.text(sessionID, message.Info.ID, "agent_message_chunk", part.Text)
		case part.Type == "text" && message.Info.Role == "user":
			b.text(sessionID, message.Info.ID, "user_message_chunk", part.Text)
		}
	}
}

func (b *bridge) text(id, message, kind, text string) {
	b.update(id, map[string]any{"sessionUpdate": kind, "messageId": message, "content": textContent(text)})
}

func textContent(text string) map[string]string {
	return map[string]string{"type": "text", "text": protocol.ClipText(text, 100_000)}
}

func toolKind(tool string) string {
	switch strings.ToLower(tool) {
	case "bash":
		return "execute"
	case "webfetch":
		return "fetch"
	case "edit", "patch", "apply_patch", "write", "deletefile", "multiedit":
		return "edit"
	case "grep", "glob":
		return "search"
	case "list", "read":
		return "read"
	default:
		return "other"
	}
}

func locations(tool string, input map[string]any) []map[string]string {
	file, _ := input["filePath"].(string)
	if file == "" && tool != "bash" {
		file, _ = input["path"].(string)
	}
	if file != "" {
		return []map[string]string{{"path": file}}
	}
	return []map[string]string{}
}

func (b *bridge) tool(sessionID string, part vendorPart) {
	state := part.State
	if state == nil || part.Tool == "tool_call" {
		return
	}
	name, id := part.Tool, part.CallID
	if name == "" {
		name = "tool"
	}
	if id == "" {
		id = part.ID
	}
	key := sessionID + ":" + id
	kind := toolKind(name)
	if !b.tools[key] {
		b.tools[key] = true
		b.update(sessionID, map[string]any{"sessionUpdate": "tool_call", "toolCallId": id, "status": "pending",
			"kind": kind, "title": name, "locations": []string{}, "rawInput": struct{}{}})
	}
	frame := map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": id,
		"kind": kind, "title": name, "rawInput": state.Input}
	switch state.Status {
	case "running":
		frame["status"], frame["locations"] = "in_progress", locations(name, state.Input)
		if output, ok := state.Metadata["output"].(string); name == "bash" && ok && output != "" {
			frame["content"] = []map[string]any{{"type": "content", "content": textContent(output)}}
		}
	case "completed":
		frame["status"] = "completed"
		if state.Title != "" {
			frame["title"] = state.Title
		}
		var output string
		if len(state.Output) > 0 && json.Unmarshal(state.Output, &output) != nil {
			output = string(state.Output)
		}
		output = protocol.ClipText(output, 100_000)
		content := []map[string]any{{"type": "content", "content": textContent(output)}}
		if name == "todowrite" {
			var todos []struct{ Content, Status string }
			if json.Unmarshal([]byte(output), &todos) == nil {
				entries := make([]map[string]string, 0, len(todos))
				for _, todo := range todos {
					if todo.Status == "cancelled" {
						todo.Status = "completed"
					}
					entries = append(entries, map[string]string{"priority": "medium", "status": todo.Status, "content": todo.Content})
				}
				b.update(sessionID, map[string]any{"sessionUpdate": "plan", "entries": entries})
			}
		}
		if file, ok := state.Input["filePath"].(string); kind == "edit" && ok {
			text, _ := state.Input["newString"].(string)
			if value, ok := state.Input["content"].(string); text == "" && ok {
				text = value
			}
			diff := map[string]any{"type": "diff", "path": file, "newText": protocol.ClipText(text, 50_000)}
			if old, ok := state.Input["oldString"].(string); ok {
				diff["oldText"] = protocol.ClipText(old, 50_000)
			}
			content = append(content, diff)
		}
		frame["content"], frame["rawOutput"] = content, output
		if exit, ok := state.Metadata["exit"].(float64); ok && output != "" {
			frame["rawOutput"] = map[string]float64{"exitCode": exit}
		}
	case "error":
		message := protocol.ClipText(state.Error, 100_000)
		frame["status"], frame["rawOutput"] = "failed", map[string]string{"error": message}
		frame["content"] = []map[string]any{{"type": "content", "content": textContent(message)}}
	default:
		return
	}
	b.update(sessionID, frame)
}

type permissionRequest struct {
	ID, SessionID, Permission string
	Patterns                  []string
	Metadata                  map[string]any
	Tool                      struct{ CallID string }
}

type permissionOutcome struct {
	Outcome struct{ Outcome, OptionID string }
}

func (b *bridge) queuePermission(owner *session, request permissionRequest) {
	b.mu.Lock()
	defer b.mu.Unlock()
	owner.permissions = append(owner.permissions, request)
	if !owner.permissionRunning {
		owner.permissionRunning = true
		go b.drainPermissions(owner)
	}
}

func (b *bridge) drainPermissions(owner *session) {
	for b.ctx.Err() == nil {
		b.mu.Lock()
		if len(owner.permissions) == 0 {
			owner.permissionRunning = false
			b.mu.Unlock()
			return
		}
		request := owner.permissions[0]
		owner.permissions[0] = permissionRequest{}
		owner.permissions = owner.permissions[1:]
		b.serial++
		id := "codearts-bridge-" + strconv.Itoa(b.serial)
		wait := make(chan permissionOutcome, 1)
		b.answers[id] = wait
		b.mu.Unlock()

		callID := request.Tool.CallID
		if callID == "" {
			callID = request.ID
		}
		title, kind, raw := request.Permission, toolKind(request.Permission), request.Metadata
		switch request.Permission {
		case "bash", "blacklisted_bash", "sandbox_risk_command":
			command, _ := request.Metadata["command"].(string)
			reason, _ := request.Metadata["warning"].(string)
			if risk, ok := request.Metadata["blacklisted"].(map[string]any); ok {
				if value, ok := risk["command"].(string); ok {
					command = value
				}
				if value, ok := risk["message"].(string); ok {
					reason = value
				}
			}
			if command == "" {
				command = strings.Join(request.Patterns, " ")
			}
			title, kind, raw = "bash", "execute", map[string]any{"command": command}
			if reason != "" {
				raw["description"] = reason
			}
		}
		encoded, _ := json.Marshal(id)
		b.send(rpcFrame{ID: encoded, Method: "session/request_permission", Params: map[string]any{
			"sessionId": owner.id, "toolCall": map[string]any{"toolCallId": callID, "status": "pending", "title": title,
				"kind": kind, "rawInput": raw, "locations": locations(title, raw)},
			"options": []map[string]string{
				{"optionId": "once", "kind": "allow_once", "name": "Allow once"},
				{"optionId": "always", "kind": "allow_always", "name": "Always allow"},
				{"optionId": "reject", "kind": "reject_once", "name": "Reject"},
			},
		}})
		reply := "reject"
		select {
		case answer := <-wait:
			if answer.Outcome.Outcome == "selected" && (answer.Outcome.OptionID == "once" || answer.Outcome.OptionID == "always") {
				reply = answer.Outcome.OptionID
			}
		case <-b.ctx.Done():
		}
		b.mu.Lock()
		delete(b.answers, id)
		b.mu.Unlock()
		dir := owner.cwd
		_ = b.vendor.Call(b.ctx, http.MethodPost, "/permission/"+request.ID+"/reply", dir, map[string]string{"reply": reply}, nil)
	}
}

func (b *bridge) answer(rawID, raw json.RawMessage) {
	var id string
	if json.Unmarshal(rawID, &id) != nil {
		return
	}
	var response permissionOutcome
	_ = json.Unmarshal(raw, &response)
	b.mu.Lock()
	wait := b.answers[id]
	b.mu.Unlock()
	if wait != nil {
		select {
		case wait <- response:
		default:
		}
	}
}
