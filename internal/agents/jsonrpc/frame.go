// Package jsonrpc defines the wire envelope shared by JSON-RPC Agents.
package jsonrpc

import "encoding/json"

// Frame is the message envelope used by Agent JSON-RPC sessions.
type Frame struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// Error contains the code, message, and optional vendor details.
type Error struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
	Info    json.RawMessage `json:"codexErrorInfo,omitempty"`
}

// Request builds an Agent call or notification, using an empty ID for a notification.
func Request(id, method string, params any) Frame {
	frame := Frame{Method: method}
	if id != "" {
		frame.ID = encodeJSON(id)
	}
	if params != nil {
		frame.Params = encodeJSON(params)
	}
	return frame
}

// ID returns the text of a string ID or the original JSON for a numeric ID.
func ID(raw json.RawMessage) string {
	var id string
	if json.Unmarshal(raw, &id) == nil {
		return id
	}
	return string(raw)
}

func encodeJSON(value any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return raw
}
