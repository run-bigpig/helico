package core

import (
	"context"
	"time"

	"github.com/google/uuid"
	"helico/internal/protocol"
)

const externalWriteApprovalWait = 20 * time.Second

type externalWriteDecision struct {
	id         string
	answered   chan struct{}
	resolution string
	once       bool
}

func (s *Server) approveExternalWrite(ctx context.Context, stage *chatSession, key [32]byte, ask chatAsk) (string, error) {
	stage.mu.Lock()
	decision := stage.externalWriteApprovals[key]
	if decision == nil {
		decision = &externalWriteDecision{id: uuid.NewString(), answered: make(chan struct{}), once: ask.Kind == "plugin-tool-write"}
		records := []chatRecord{{Dir: "ask", At: time.Now().UnixMilli(), RequestID: decision.id, Ask: &ask}}
		if err := appendChatRecords(stage.logPath, records); err != nil {
			stage.mu.Unlock()
			return "", err
		}
		if stage.externalWriteApprovals == nil {
			stage.externalWriteApprovals = make(map[[32]byte]*externalWriteDecision)
		}
		stage.externalWriteApprovals[key] = decision
		if err := s.applyChatRecords(s.ctx, stage, records); err != nil {
			delete(stage.externalWriteApprovals, key)
			stage.mu.Unlock()
			return "", err
		}
		go s.broadcastConversation(s.ctx, stage.conversationID)
	}
	stage.mu.Unlock()
	timer := time.NewTimer(externalWriteApprovalWait)
	defer timer.Stop()
	select {
	case <-decision.answered:
		stage.mu.Lock()
		defer stage.mu.Unlock()
		if stage.externalWriteApprovals[key] != decision {
			return "denied", nil
		}
		delete(stage.externalWriteApprovals, key)
		return decision.resolution, nil
	case <-stage.done:
		return "denied", nil
	case <-ctx.Done():
		return "", ctx.Err()
	case <-timer.C:
		return "awaiting", nil
	}
}

// The conversation's stage is locked by the response handler.
func (s *Server) answerExternalWrite(ctx context.Context, stage *chatSession, input conversationInput) error {
	var resolution string
	switch input.Decision {
	case "allow":
		resolution = "allowed"
	case "allowForSession":
		resolution = "allowedForSession"
	case "deny":
		resolution = "denied"
	}
	if input.Choice != "" || resolution == "" {
		return protocol.Reject("chat-option-invalid", "this request does not offer that decision")
	}
	for _, decision := range stage.externalWriteApprovals {
		if decision.id != input.RequestID || decision.resolution != "" {
			continue
		}
		if decision.once && input.Decision == "allowForSession" {
			return protocol.Reject("chat-option-invalid", "this write must be approved individually")
		}
		records := []chatRecord{{Dir: "answer", At: time.Now().UnixMilli(), RequestID: input.RequestID, Resolution: resolution}}
		if err := appendChatRecords(stage.logPath, records); err != nil {
			return err
		}
		decision.resolution = resolution
		if resolution == "allowedForSession" {
			decision.resolution = "allowed"
		}
		close(decision.answered)
		return s.applyChatRecords(ctx, stage, records)
	}
	return protocol.Reject("chat-request-gone", "this request is no longer waiting for an answer")
}
