package mcp

import (
	"encoding/json"
	"fmt"
	"sync"
)

type message map[string]json.RawMessage

func decodeMessage(data []byte) message {
	var msg message
	if json.Unmarshal(data, &msg) != nil {
		return nil
	}
	return msg
}

func (msg message) text(key string) string {
	var value string
	_ = json.Unmarshal(msg[key], &value)
	return value
}

func (msg message) method() string { return msg.text("method") }

func (msg message) requested() bool {
	return len(msg["id"]) != 0 && string(msg["id"]) != "null" && msg.method() != ""
}

func (filter *readOnlyFilter) discard(msg message) bool {
	return filter != nil && msg.method() == "tools/call" && !msg.requested()
}

func replyError(id json.RawMessage, code int, text string) message {
	data, _ := json.Marshal(struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}{code, text})
	return message{"jsonrpc": json.RawMessage(`"2.0"`), "id": id, "error": data}
}

type readOnlyFilter struct {
	mu      sync.Mutex
	listing map[string]bool
	allowed map[string]bool
}

func newReadOnlyFilter() *readOnlyFilter {
	return &readOnlyFilter{listing: make(map[string]bool), allowed: make(map[string]bool)}
}

func (filter *readOnlyFilter) fromAgent(msg message) message {
	if filter == nil || !msg.requested() {
		return nil
	}
	filter.mu.Lock()
	defer filter.mu.Unlock()
	switch msg.method() {
	case "tools/list":
		filter.listing[string(msg["id"])] = true
	case "tools/call":
		name := decodeMessage(msg["params"]).text("name")
		if !filter.allowed[name] {
			return replyError(msg["id"], -32602, fmt.Sprintf("这里只能用只读工具，%s 不在其中", name))
		}
	}
	return nil
}

func (filter *readOnlyFilter) fromServer(msg message) message {
	if filter == nil || msg.method() != "" || len(msg["id"]) == 0 {
		return msg
	}
	filter.mu.Lock()
	defer filter.mu.Unlock()
	id := string(msg["id"])
	if !filter.listing[id] {
		return msg
	}
	delete(filter.listing, id)
	result := decodeMessage(msg["result"])
	var tools []json.RawMessage
	if json.Unmarshal(result["tools"], &tools) != nil {
		return msg
	}
	allowed := make([]json.RawMessage, 0, len(tools))
	for _, encoded := range tools {
		tool := decodeMessage(encoded)
		name := tool.text("name")
		annotations := decodeMessage(tool["annotations"])
		if name == "" || string(annotations["readOnlyHint"]) != "true" {
			delete(filter.allowed, name)
			continue
		}
		filter.allowed[name] = true
		allowed = append(allowed, encoded)
	}
	result["tools"], _ = json.Marshal(allowed)
	msg["result"], _ = json.Marshal(result)
	return msg
}
