package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"helico/internal/daemon"
	"helico/internal/protocol"
)

const agentTerminalTool = "helico_terminal_run"
const terminalApprovalWait = 20 * time.Second

type terminalCommand struct{ text, cwd string }

type terminalDecision struct {
	id, resolution string
	answered       chan struct{}
}

func (s *Server) agentTerminalCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var input struct {
		ConversationID, ID, Command, Cwd string
		Tail                             int
		Close                            bool
	}
	input.Tail = 8000
	fields, err := object(raw)
	if err != nil || json.Unmarshal(raw, &input) != nil || !channelUUID(input.ConversationID) {
		return nil, invalid("expected a conversation UUID")
	}
	if method == "terminals.run" {
		input.Command = strings.TrimSpace(input.Command)
		if input.Command == "" || textLength(input.Command) > 4000 || strings.ContainsRune(input.Command, 0) || string(fields["cwd"]) == "null" {
			return nil, invalid("command must contain 1–4000 characters and cwd must be a string")
		}
		return s.runAgentTerminal(ctx, input.ConversationID, terminalCommand{input.Command, strings.TrimSpace(input.Cwd)})
	}
	if !channelUUID(input.ID) || method == "terminals.read" && (input.Tail < 200 || input.Tail > 50_000 || string(fields["tail"]) == "null") ||
		method == "terminals.stop" && string(fields["close"]) == "null" {
		return nil, invalid("invalid terminal UUID, tail, or close option")
	}
	terminals, err := s.db.Terminals(ctx)
	if err != nil {
		return nil, err
	}
	index := slices.IndexFunc(terminals, func(terminal protocol.Terminal) bool {
		return terminal.ID == input.ID && terminal.ConversationID != nil && *terminal.ConversationID == input.ConversationID
	})
	if index < 0 {
		return nil, protocol.Reject("terminal-not-found", "no such terminal of this conversation")
	}
	terminal := terminals[index]
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	ref := map[string]string{"sessionId": terminal.SessionID}
	if method == "terminals.read" {
		output := protocol.TerminalOutput{ID: terminal.ID, Command: terminal.Title, ExitCode: terminal.ExitCode}
		if terminal.Command != nil {
			output.Command = *terminal.Command
		}
		var snapshot daemon.Snapshot
		conn, err := s.sessionDaemon(ctx)
		if err == nil && conn.Call(ctx, "attach", ref, &snapshot) == nil {
			output.Output, output.Truncated = terminalOutputTail(snapshot.Buffer, input.Tail)
			output.Truncated = output.Truncated || snapshot.BufferStart > 0
			output.Running = !terminal.Exited && !snapshot.Exited
			if output.ExitCode == nil {
				output.ExitCode = snapshot.ExitCode
			}
		}
		return output, ctx.Err()
	}
	if input.Close || !terminal.Exited {
		conn, err := s.sessionDaemon(ctx)
		if err != nil {
			return nil, err
		}
		if input.Close {
			err = s.closeTerminal(ctx, conn, terminal.SessionID)
		} else {
			err = conn.Call(ctx, "kill", ref, nil)
		}
		if err != nil {
			return nil, err
		}
	}
	return map[string]bool{"ok": true, "closed": input.Close}, nil
}

func terminalOutputTail(buffer string, limit int) (string, bool) {
	output := strings.TrimRight(plainTerminalOutput(buffer), "\n")
	for offset := len(output); offset > 0; {
		character, size := utf8.DecodeLastRuneInString(output[:offset])
		limit--
		if character >= 0x10000 {
			limit--
		}
		if limit < 0 {
			return output[offset:], true
		}
		offset -= size
	}
	return output, false
}

func (s *Server) runAgentTerminal(ctx context.Context, conversationID string, command terminalCommand) (protocol.TerminalRun, error) {
	conversation, err := s.db.Conversation(ctx, conversationID)
	if err != nil {
		return protocol.TerminalRun{}, err
	}
	if conversation.WorkspaceReadOnly || conversation.PlanOnly || discussionModeRestrictsTools(conversation) {
		return protocol.TerminalRun{}, protocol.Reject("read-only-workspace", "read-only-workspace")
	}
	if conversation.ArchivedAt != nil {
		return protocol.TerminalRun{}, protocol.Reject("conversation-archived", "take the conversation out of the archive first")
	}
	if command.cwd == "" {
		command.cwd = conversation.WorkspacePath
	}
	if info, err := os.Stat(command.cwd); !filepath.IsAbs(command.cwd) || err != nil || !info.IsDir() {
		command.cwd = s.home
	}
	if _, err := s.readyDaemon(ctx); err != nil {
		return protocol.TerminalRun{}, err
	}
	var stage *chatSession
	if conversation.SessionID != nil {
		if value, found := s.chatSessions.Load(*conversation.SessionID); found {
			stage = value.(*chatSession)
		}
	}
	if stage == nil || stage.conversationID != conversationID {
		return protocol.TerminalRun{Outcome: "denied"}, nil
	}
	stage.mu.Lock()
	err = stage.canRunTerminal()
	stage.mu.Unlock()
	if err != nil {
		return protocol.TerminalRun{}, err
	}
	switch conversation.Agent {
	case "claude", "cursor", "zcode":
		// These agents ask for permission to call the MCP tool themselves.
	default:
		outcome, err := s.approveAgentTerminal(ctx, stage, command)
		if err != nil || outcome != "allowed" {
			return protocol.TerminalRun{Outcome: outcome}, err
		}
	}
	conn, err := s.readyDaemon(ctx)
	if err != nil {
		return protocol.TerminalRun{}, err
	}
	stage.mu.Lock()
	defer stage.mu.Unlock()
	if err := stage.canRunTerminal(); err != nil {
		return protocol.TerminalRun{}, err
	}
	current, err := s.db.Conversation(ctx, conversationID)
	if err != nil {
		return protocol.TerminalRun{}, err
	}
	if current.SessionID == nil || *current.SessionID != stage.sessionID || current.ArchivedAt != nil {
		return protocol.TerminalRun{}, protocol.Reject("chat-not-running", "the conversation has changed")
	}
	if current.WorkspaceReadOnly || current.PlanOnly || discussionModeRestrictsTools(current) {
		return protocol.TerminalRun{}, protocol.Reject("read-only-workspace", "read-only-workspace")
	}
	title := command.text
	if textLength(title) > 60 {
		title = protocol.ClipText(title, 59) + "…"
	}
	shell, args := projectCommand(command.text)
	terminal, err := s.spawnTerminal(ctx, conn, daemon.Launch{
		Command: shell, Args: args, Cwd: command.cwd, Cols: 120, Rows: 32, Env: map[string]string{"HELICO_OWNER": "conversation:" + conversationID},
	}, protocol.Terminal{ID: uuid.NewString(), Cwd: command.cwd, Title: title, CreatedAt: time.Now().UnixMilli(),
		ConversationID: &conversationID, Command: &command.text})
	if err != nil {
		return protocol.TerminalRun{}, err
	}
	return protocol.TerminalRun{Outcome: "started", Terminal: &terminal}, nil
}

func (stage *chatSession) canRunTerminal() error {
	if stage.exited || stage.stopping || stage.starting || stage.interrupting {
		return protocol.Reject("chat-not-running", "the conversation is not running")
	}
	if stage.chat.permission == "plan" || stage.chat.permission == "readOnly" {
		return protocol.Reject("read-only-workspace", "read-only-workspace")
	}
	return nil
}

func (s *Server) approveAgentTerminal(ctx context.Context, stage *chatSession, command terminalCommand) (string, error) {
	stage.mu.Lock()
	if _, allowed := s.terminalAllowances.Load(stage.conversationID); allowed {
		stage.mu.Unlock()
		return "allowed", nil
	}
	if err := stage.canRunTerminal(); err != nil {
		stage.mu.Unlock()
		return "", err
	}
	decision := stage.terminalApprovals[command]
	if decision == nil {
		decision = &terminalDecision{id: uuid.NewString(), answered: make(chan struct{})}
		records := []chatRecord{{Dir: "ask", At: time.Now().UnixMilli(), RequestID: decision.id,
			Ask: &chatAsk{Kind: "terminal-run", Command: command.text, Cwd: command.cwd}}}
		if err := appendChatRecords(stage.logPath, records); err != nil {
			stage.mu.Unlock()
			return "", err
		}
		if stage.terminalApprovals == nil {
			stage.terminalApprovals = make(map[terminalCommand]*terminalDecision)
		}
		stage.terminalApprovals[command] = decision
		if err := s.applyChatRecords(s.ctx, stage, records); err != nil {
			delete(stage.terminalApprovals, command)
			stage.mu.Unlock()
			return "", err
		}
		go s.broadcastConversation(s.ctx, stage.conversationID)
	}
	stage.mu.Unlock()

	timer := time.NewTimer(terminalApprovalWait)
	defer timer.Stop()
	select {
	case <-decision.answered:
		stage.mu.Lock()
		defer stage.mu.Unlock()
		if decision.resolution == "allowedForSession" {
			return "allowed", nil
		}
		if stage.terminalApprovals[command] != decision {
			return "denied", nil
		}
		delete(stage.terminalApprovals, command)
		return decision.resolution, nil
	case <-stage.done:
		return "denied", nil
	case <-ctx.Done():
		return "", ctx.Err()
	case <-timer.C:
		return "awaiting", nil
	}
}

// The ordinary conversation response handler holds stage.mu.
func (s *Server) answerTerminalApproval(ctx context.Context, stage *chatSession, input conversationInput) error {
	resolution := ""
	switch input.Decision {
	case "allow":
		resolution = "allowed"
	case "allowForSession":
		resolution = "allowedForSession"
	case "deny":
		resolution = "denied"
	}
	if resolution == "" || input.Choice != "" {
		return protocol.Reject("chat-option-invalid", "this request does not offer that decision")
	}
	for command, decision := range stage.terminalApprovals {
		if decision.id != input.RequestID || decision.resolution != "" {
			continue
		}
		records := []chatRecord{{Dir: "answer", At: time.Now().UnixMilli(), RequestID: input.RequestID, Resolution: resolution}}
		if err := appendChatRecords(stage.logPath, records); err != nil {
			return err
		}
		decision.resolution = resolution
		if resolution == "allowedForSession" {
			s.terminalAllowances.Store(stage.conversationID, true)
			delete(stage.terminalApprovals, command)
		}
		close(decision.answered)
		return s.applyChatRecords(ctx, stage, records)
	}
	return protocol.Reject("chat-request-gone", "this request is no longer waiting for an answer")
}

func (stage *chatSession) cancelTerminalApproval(id string) {
	for command, decision := range stage.terminalApprovals {
		if decision.id != id {
			continue
		}
		delete(stage.terminalApprovals, command)
		if decision.resolution == "" {
			close(decision.answered)
		}
		return
	}
}
