// Package claude adapts the Claude Code streaming CLI.
package claude

import (
	"encoding/json"
	"maps"
	"strings"
)

// Frame represents a message in the Claude Code stream.
type Frame struct {
	Type       string                                 `json:"type"`
	Subtype    string                                 `json:"subtype"`
	ID         string                                 `json:"request_id"`
	Request    Permission                             `json:"request"`
	Response   Response                               `json:"response"`
	Message    Message                                `json:"message"`
	Event      Stream                                 `json:"event"`
	SessionID  string                                 `json:"session_id"`
	ParentTool string                                 `json:"parent_tool_use_id"`
	Permission string                                 `json:"permissionMode"`
	Model      string                                 `json:"model"`
	Result     string                                 `json:"result"`
	Suggestion *string                                `json:"suggestion"`
	Errors     []string                               `json:"errors"`
	Failed     bool                                   `json:"is_error"`
	Terminal   string                                 `json:"terminal_reason"`
	Duration   *int64                                 `json:"duration_ms"`
	UUID       string                                 `json:"uuid"`
	Replay     bool                                   `json:"isReplay"`
	Usage      *Usage                                 `json:"usage"`
	ModelUsage map[string]struct{ ContextWindow int } `json:"modelUsage"`
	NumTurns   *int                                   `json:"num_turns"`
	TaskID     string                                 `json:"task_id"`
	TaskTool   string                                 `json:"tool_use_id"`
	TaskType   string                                 `json:"task_type"`
	Background bool                                   `json:"is_backgrounded"`
	Status     string                                 `json:"status"`
	Summary    string                                 `json:"summary"`
	Detail     string                                 `json:"detail"`
	ToolResult json.RawMessage                        `json:"tool_use_result"`
	Commands   []Command                              `json:"commands"`
	RateLimit  *RateLimit                             `json:"rate_limit_info"`
}

// Permission describes a control request or tool approval.
type Permission struct {
	Subtype           string                       `json:"subtype"`
	Tool              string                       `json:"tool_name"`
	ToolUseID         string                       `json:"tool_use_id"`
	Input             map[string]json.RawMessage   `json:"input"`
	Suggestions       []json.RawMessage            `json:"permission_suggestions"`
	Description       string                       `json:"description"`
	Reason            string                       `json:"decision_reason"`
	Mode              string                       `json:"mode"`
	Model             string                       `json:"model"`
	Settings          struct{ EffortLevel string } `json:"settings"`
	TaskID            string                       `json:"task_id"`
	PromptSuggestions bool                         `json:"promptSuggestions"`
	Paused            bool                         `json:"paused"`
}

// Response is the payload of a control response.
type Response struct {
	Subtype string          `json:"subtype"`
	ID      string          `json:"request_id"`
	Body    json.RawMessage `json:"response,omitempty"`
	Error   string          `json:"error,omitempty"`
}

// Message contains a user or assistant message.
type Message struct {
	ID      string          `json:"id"`
	Content json.RawMessage `json:"content"`
	Usage   *Usage          `json:"usage"`
}

// Usage tracks input, cached input, and output tokens.
type Usage struct {
	Input      int `json:"input_tokens"`
	CacheWrite int `json:"cache_creation_input_tokens"`
	CacheRead  int `json:"cache_read_input_tokens"`
	Output     int `json:"output_tokens"`
}

// TotalInput includes tokens read from or written to cache.
func (u Usage) TotalInput() int { return u.Input + u.CacheWrite + u.CacheRead }

// Stream carries a partial message or content block.
type Stream struct {
	Type    string  `json:"type"`
	Index   int     `json:"index"`
	Message Message `json:"message"`
	Block   Block   `json:"content_block"`
	Delta   Block   `json:"delta"`
}

// Block holds text, reasoning, tool input, or a tool result.
type Block struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	Error     bool            `json:"is_error"`
}

// Model represents a model in the initialization response.
type Model struct {
	ID          string   `json:"value"`
	Resolved    string   `json:"resolvedModel"`
	Label       string   `json:"displayName"`
	Description *string  `json:"description"`
	Efforts     []string `json:"supportedEffortLevels"`
	Auto        bool     `json:"supportsAutoMode"`
}

// Command describes a slash command advertised by Claude Code.
type Command struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Argument    string `json:"argumentHint"`
	Builtin     bool   `json:"builtin"`
}

// Initialization contains the advertised models, commands, and permission mode.
type Initialization struct {
	Models     []Model   `json:"models"`
	Commands   []Command `json:"commands"`
	Permission string    `json:"current_permission_mode"`
}

// Settings contains the model and effort returned by a settings request.
type Settings struct {
	Effective struct {
		EffortLevel string `json:"effortLevel,omitempty"`
	} `json:"effective"`
	Applied struct {
		Model  string `json:"model,omitempty"`
		Effort string `json:"effort,omitempty"`
	} `json:"applied"`
}

// RateLimit carries the quota status and reset windows.
type RateLimit struct {
	Status   string                     `json:"status"`
	Kind     string                     `json:"rateLimitType,omitempty"`
	ResetsAt json.RawMessage            `json:"resetsAt,omitempty"`
	Windows  map[string]json.RawMessage `json:"unifiedWindows,omitempty"`
}

// Request constructs a stream control request.
func Request(id, subtype string, fields map[string]any) json.RawMessage {
	request := make(map[string]any, len(fields)+1)
	maps.Copy(request, fields)
	request["subtype"] = subtype
	return encodeJSON(map[string]any{"type": "control_request", "request_id": id, "request": request})
}

// Reply constructs a success or error response to a control request.
func Reply(id, subtype string, body any) json.RawMessage {
	response := map[string]any{"subtype": subtype, "request_id": id}
	if subtype == "success" {
		response["response"] = body
	} else {
		response["error"] = body
	}
	return encodeJSON(map[string]any{"type": "control_response", "response": response})
}

// Allow builds a tool approval with the original or updated input.
func Allow(input map[string]json.RawMessage, permissions any) map[string]any {
	decision := map[string]any{"behavior": "allow", "updatedInput": input}
	if permissions != nil {
		decision["updatedPermissions"] = permissions
	}
	return decision
}

// Deny builds a tool denial, using a fallback message when no note is supplied.
func Deny(note, fallback string) map[string]any {
	if note == "" {
		note = fallback
	}
	return map[string]any{"behavior": "deny", "message": note}
}

// LoggedFrame removes image data and transient quota details from persisted frames.
func LoggedFrame(raw json.RawMessage) (json.RawMessage, *RateLimit) {
	var frame Frame
	if json.Unmarshal(raw, &frame) != nil {
		return raw, nil
	}
	if frame.Type == "rate_limit_event" {
		if limit := frame.RateLimit; limit != nil && limit.Status == "rejected" {
			refusal := RateLimit{Status: limit.Status, Kind: limit.Kind, ResetsAt: limit.ResetsAt}
			return encodeJSON(map[string]any{"type": frame.Type, "rate_limit_info": refusal}), limit
		}
		return json.RawMessage("null"), frame.RateLimit
	}
	if frame.Type == "control_response" && strings.HasPrefix(frame.Response.ID, "helico-suggestions-") {
		frame.Response.Body = nil
		return encodeJSON(struct {
			Type     string   `json:"type"`
			Response Response `json:"response"`
		}{frame.Type, frame.Response}), nil
	}
	if frame.Type == "control_response" && frame.Response.Subtype == "success" {
		switch frame.Response.ID {
		case "helico-init":
			var init Initialization
			_ = json.Unmarshal(frame.Response.Body, &init)
			return Reply(frame.Response.ID, "success", init), nil
		case "helico-settings":
			var settings Settings
			_ = json.Unmarshal(frame.Response.Body, &settings)
			return Reply(frame.Response.ID, "success", settings), nil
		}
	}
	if frame.Type == "user" || frame.Type == "assistant" {
		var data map[string]any
		if json.Unmarshal(raw, &data) == nil && stripClaudeImageBytes(data) {
			return encodeJSON(data), nil
		}
	}
	return raw, nil
}

func stripClaudeImageBytes(value any) bool {
	changed := false
	switch node := value.(type) {
	case map[string]any:
		if node["type"] == "base64" {
			if _, exists := node["data"]; exists {
				delete(node, "data")
				return true
			}
		}
		for _, field := range node {
			changed = stripClaudeImageBytes(field) || changed
		}
	case []any:
		for _, child := range node {
			changed = stripClaudeImageBytes(child) || changed
		}
	}
	return changed
}

func encodeJSON(value any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return raw
}
