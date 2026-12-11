package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) dshCommandScope(ctx context.Context, c *client, raw json.RawMessage) (protocol.DSHCommandScope, error) {
	var input protocol.DSHCommand
	if json.Unmarshal(raw, &input) != nil {
		return protocol.DSHCommandScope{}, invalid("invalid DSH command")
	}
	conversation, stage, err := s.lockDSHToolStage(ctx, c)
	if err != nil || stage == nil {
		if err == nil {
			err = protocol.Reject("chat-not-running", "the DSH turn has ended")
		}
		return protocol.DSHCommandScope{}, err
	}
	defer stage.mu.Unlock()
	scope, approval, err := dshCommandPolicy(conversation, stage, input)
	if err != nil || !approval {
		return scope, err
	}
	id := "helico:dsh-command:" + input.ApprovalID
	grant := stage.chat.dshGrants[id]
	item := stage.chat.items["a:"+id]
	if !channelUUID(input.ApprovalID) || item == nil || item["resolution"] != "allowed" ||
		grant.turn != stage.chat.turnRef || grant.digest != dshCommandDigest(input, scope) {
		return protocol.DSHCommandScope{}, protocol.Reject("command-approval-required", "this DSH command needs a matching one-time approval")
	}
	records := []chatRecord{{Dir: "dsh-command-use", At: time.Now().UnixMilli(), RequestID: id}}
	if err := appendChatRecords(stage.logPath, records); err != nil {
		return protocol.DSHCommandScope{}, err
	}
	return scope, s.applyChatRecords(ctx, stage, records)
}

func (s *Server) authorizeDSHJobControl(ctx context.Context, c *client) error {
	conversation, stage, err := s.lockDSHToolStage(ctx, c)
	if err != nil {
		return err
	}
	if stage == nil {
		return protocol.Reject("chat-not-running", "the DSH turn has ended")
	}
	defer stage.mu.Unlock()
	if dshCommandsReadOnly(conversation, stage) {
		return protocol.Reject("command-readonly", "job_kill is unavailable in this read-only mode")
	}
	return nil
}

func dshCommandsReadOnly(conversation store.Conversation, stage *chatSession) bool {
	return conversation.PlanOnly || conversation.WorkspaceReadOnly || discussionModeRestrictsTools(conversation) ||
		!stage.chat.dshModeControl || stage.chat.permission == "plan" || stage.chat.permission == "readOnly"
}

func prepareDSHCommandApproval(conversation store.Conversation, stage *chatSession, input *protocol.DSHCommand) (bool, chatAsk, error) {
	if input == nil || input.SandboxPermissions != "danger-full-access" || input.ApprovalID != "" {
		return false, chatAsk{}, invalid("request a command and explain why it needs wider permissions")
	}
	scope, approval, err := dshCommandPolicy(conversation, stage, *input)
	if err != nil || !approval {
		return !approval && err == nil, chatAsk{}, err
	}
	return false, chatAsk{Kind: "dsh-command", Title: protocol.ClipText(input.Command, 2000),
		Detail: scope.Workdir + "\n" + strings.TrimSpace(input.Justification), Digest: dshCommandDigest(*input, scope)}, nil
}

func dshCommandDigest(input protocol.DSHCommand, scope protocol.DSHCommandScope) string {
	input.Workdir, input.ApprovalID = scope.Workdir, ""
	digest := sha256.Sum256(encodeJSON(input))
	return hex.EncodeToString(digest[:])
}

func dshCommandPolicy(conversation store.Conversation, stage *chatSession, input protocol.DSHCommand) (protocol.DSHCommandScope, bool, error) {
	var scope protocol.DSHCommandScope
	if input.Shell != "bash" && input.Shell != "pwsh" || strings.TrimSpace(input.Command) == "" ||
		len(input.Command) > 100000 || strings.ContainsRune(input.Command, 0) ||
		strings.TrimSpace(input.Description) == "" || textLength(input.Description) > 2000 ||
		len(input.Workdir) > 32768 || strings.ContainsRune(input.Workdir, 0) || input.TimeoutMS < 0 || input.TimeoutMS > 600000 {
		return scope, false, invalid("invalid DSH command, working directory, or timeout")
	}
	workdir := input.Workdir
	if !filepath.IsAbs(workdir) {
		workdir = filepath.Join(conversation.WorkspacePath, workdir)
	}
	workdir, err := dshExistingPath(workdir)
	if err != nil {
		return scope, false, protocol.Reject("command-workdir", "cannot resolve the DSH command working directory")
	}
	info, err := os.Stat(workdir)
	if err != nil || !info.IsDir() {
		return scope, false, protocol.Reject("command-workdir", "the DSH command working directory must be a directory")
	}
	scope.Workdir = workdir
	mode := stage.chat.permission
	if dshCommandsReadOnly(conversation, stage) || input.SandboxPermissions == "read-only" {
		if input.SandboxPermissions != "" && input.SandboxPermissions != "read-only" || !dshReadCommand(input.Shell, input.Command) {
			return scope, false, protocol.Reject("command-readonly", "this DSH mode only allows simple read-only commands")
		}
		scope.Mode = "read-only"
		return scope, false, nil
	}
	if !slices.Contains([]string{"ask", "acceptEdits", "bypass"}, mode) {
		return scope, false, protocol.Reject("command-readonly", "DSH commands are unavailable in this mode")
	}
	if input.SandboxPermissions != "" && input.SandboxPermissions != "workspace-write" && input.SandboxPermissions != "danger-full-access" {
		return scope, false, invalid("invalid DSH command sandbox permissions")
	}
	bypass := mode == "bypass" && conversation.AllowBypass && len(stage.chat.references) == 0
	if input.SandboxPermissions == "danger-full-access" {
		if len(stage.chat.references) != 0 || !bypass && mode != "ask" {
			return scope, false, protocol.Reject("command-outside-project", "this DSH mode cannot widen command permissions")
		}
		if strings.TrimSpace(input.Justification) == "" || textLength(input.Justification) > 2000 {
			return scope, false, invalid("provide a justification for widening DSH command permissions")
		}
		scope.Mode = "danger-full-access"
		return scope, !bypass, nil
	}
	if bypass && input.SandboxPermissions == "" {
		scope.Mode = "danger-full-access"
		return scope, false, nil
	}
	roots, err := dshWritableRoots(conversation, stage.chat.knowledge)
	if err != nil {
		return scope, false, err
	}
	root, _ := fileLocation(workdir, roots)
	if root == nil || filepath.Dir(*root) == *root {
		return scope, false, protocol.Reject("command-outside-project", "DSH commands can only write inside one project at a time")
	}
	for _, reference := range stage.chat.references {
		canonical, err := dshRealPath(reference)
		if err != nil {
			return scope, false, protocol.Reject("command-readonly", "cannot verify a protected directory")
		}
		containsReference, _ := fileLocation(canonical, []string{*root})
		insideReference, _ := fileLocation(*root, []string{canonical})
		if containsReference != nil || insideReference != nil {
			return scope, false, protocol.Reject("command-readonly", "this command workspace overlaps a read-only reference directory")
		}
	}
	scope.Mode, scope.Root = "workspace-write", *root
	return scope, false, nil
}

func dshReadCommand(shell, command string) bool {
	if strings.ContainsAny(command, ";&|<>`$\r\n()") || shell == "bash" && strings.ContainsRune(command, '\\') ||
		shell == "pwsh" && strings.ContainsAny(command, "{}") {
		return false
	}
	words := strings.Fields(command)
	if len(words) == 0 {
		return false
	}
	if shell == "pwsh" {
		for i := range words {
			words[i] = strings.ToLower(words[i])
		}
	}
	if (words[0] == "git" || shell == "pwsh" && words[0] == "git.exe") && len(words) > 1 {
		return slices.Contains([]string{"log", "diff", "show", "status", "blame", "rev-parse", "ls-files", "grep"}, words[1])
	}
	if shell == "pwsh" {
		return slices.Contains([]string{"get-location", "get-childitem", "get-item", "get-content", "measure-object",
			"select-string", "resolve-path", "test-path", "pwd", "ls", "dir", "cat", "type"}, words[0])
	}
	return slices.Contains([]string{"ls", "cat", "head", "tail", "wc", "pwd", "rg", "grep", "tree", "file", "stat", "which", "du", "df"}, words[0])
}
