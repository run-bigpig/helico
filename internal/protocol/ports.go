package protocol

import (
	"encoding/json"
	"errors"
)

type PortRef struct {
	SessionID string `json:"sessionId"`
	PID       int    `json:"pid"`
	StartedAt string `json:"startedAt"`
	Port      int    `json:"port"`
	Address   string `json:"address"`
}

func ParsePortRef(raw json.RawMessage) (PortRef, error) {
	var input struct {
		PortRef
		SessionID *string `json:"sessionId"`
	}
	if err := json.Unmarshal(raw, &input); err != nil || input.SessionID == nil ||
		input.PID <= 0 || input.StartedAt == "" || input.Port < 1 || input.Port > 65535 || input.Address == "" {
		return PortRef{}, errors.New("expected a listening port reference")
	}
	input.PortRef.SessionID = *input.SessionID
	return input.PortRef, nil
}

type HostedPort struct {
	PortRef
	Command string  `json:"command"`
	CanStop bool    `json:"canStop"`
	Cwd     *string `json:"cwd,omitempty"`
	Owner   string  `json:"owner,omitempty"`
}

type ListeningPort struct {
	HostedPort
	TerminalID     *string `json:"terminalId"`
	ConversationID *string `json:"conversationId"`
	TaskID         *string `json:"taskId"`
	Cwd            string  `json:"cwd"`
	Label          *string `json:"label"`
}

type PortList struct {
	Ports   []ListeningPort `json:"ports"`
	Problem *string         `json:"problem"`
}
