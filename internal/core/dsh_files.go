package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) dshChangeFile(ctx context.Context, c *client, raw json.RawMessage) (protocol.DSHFileResult, error) {
	var result protocol.DSHFileResult
	var input protocol.DSHFileChange
	if json.Unmarshal(raw, &input) != nil || !validDSHFileChange(input) {
		return result, invalid("invalid DSH file change")
	}
	conversation, stage, err := s.lockDSHToolStage(ctx, c)
	if err != nil {
		return result, err
	}
	if stage == nil {
		return result, protocol.Reject("chat-not-running", "the DSH turn has ended")
	}
	defer stage.mu.Unlock()
	bypass, err := dshFilePermissions(conversation, stage)
	if err != nil {
		return result, err
	}
	escalation := input.SandboxPermissions == "danger-full-access"
	if escalation && !bypass && stage.chat.permission != "ask" {
		return result, protocol.Reject("file-outside-project", "automatic DSH cannot widen file permissions")
	}
	s.fileWrites.Lock()
	defer s.fileWrites.Unlock()
	if err := ctx.Err(); err != nil {
		return result, err
	}
	allowOutside := escalation || bypass && input.SandboxPermissions != "workspace-write"
	path, root, err := dshFileTarget(conversation, stage.chat.references, stage.chat.knowledge, input.Path, allowOutside)
	if err != nil {
		return result, err
	}
	if escalation && !bypass {
		if err := s.consumeDSHFileApproval(ctx, stage, input, path); err != nil {
			return result, err
		}
	}
	return changeWorkspaceTextFile(ctx, root, path, input)
}

func changeWorkspaceTextFile(ctx context.Context, root, path string, input protocol.DSHFileChange) (protocol.DSHFileResult, error) {
	parent, err := openDSHFileParent(root, filepath.Dir(path), input.Content != nil)
	if err != nil {
		return protocol.DSHFileResult{}, protocol.Reject("file-unwritable", "cannot open the file's directory: "+input.Path)
	}
	defer parent.Close()
	replaced, err := changeDSHTextFile(ctx, parent, filepath.Base(path), input)
	return protocol.DSHFileResult{Path: path, Replaced: replaced}, err
}

func dshFilePermissions(conversation store.Conversation, stage *chatSession) (bool, error) {
	if conversation.WorkspaceReadOnly || conversation.PlanOnly || !stage.chat.dshModeControl ||
		!slices.Contains([]string{"ask", "acceptEdits", "bypass"}, stage.chat.permission) {
		return false, protocol.Reject("file-readonly", "DSH file changes are unavailable in this read-only mode")
	}
	return stage.chat.permission == "bypass" && conversation.AllowBypass && len(stage.chat.references) == 0, nil
}

func prepareDSHFileApproval(conversation store.Conversation, stage *chatSession, input protocol.DSHFileChange) (bool, chatAsk, error) {
	if !validDSHFileChange(input) || input.SandboxPermissions != "danger-full-access" || input.ApprovalID != "" {
		return false, chatAsk{}, invalid("request a file change and explain why it requires wider permissions")
	}
	bypass, err := dshFilePermissions(conversation, stage)
	if err != nil || bypass {
		return bypass, chatAsk{}, err
	}
	if stage.chat.permission != "ask" {
		return false, chatAsk{}, protocol.Reject("file-outside-project", "automatic DSH cannot widen file permissions")
	}
	path, _, err := dshFileTarget(conversation, stage.chat.references, stage.chat.knowledge, input.Path, true)
	if err != nil {
		return false, chatAsk{}, err
	}
	return false, chatAsk{Kind: "dsh-file", Title: path, Detail: strings.TrimSpace(input.Justification), Digest: dshFileDigest(input, path)}, nil
}

func dshFileDigest(input protocol.DSHFileChange, path string) string {
	input.Path, input.ApprovalID = path, ""
	digest := sha256.Sum256(encodeJSON(input))
	return hex.EncodeToString(digest[:])
}

func (s *Server) answerDSHOnce(ctx context.Context, stage *chatSession, input conversationInput) error {
	if input.Choice != "" {
		return invalid("the DSH approval request has no choices")
	}
	switch input.Decision {
	case "allow":
		return s.recordDSHAnswer(ctx, stage, input.RequestID, "allowed", nil, "")
	case "deny":
		return s.recordDSHAnswer(ctx, stage, input.RequestID, "denied", nil, "")
	default:
		return protocol.Reject("chat-option-invalid", "DSH approvals apply to one call")
	}
}

func (s *Server) consumeDSHFileApproval(ctx context.Context, stage *chatSession, input protocol.DSHFileChange, path string) error {
	id := "helico:dsh-file:" + input.ApprovalID
	grant := stage.chat.dshGrants[id]
	item := stage.chat.items["a:"+id]
	if !channelUUID(input.ApprovalID) || item == nil || item["resolution"] != "allowed" ||
		grant.turn != stage.chat.turnRef || grant.digest != dshFileDigest(input, path) {
		return protocol.Reject("file-approval-required", "this file change needs a matching one-time approval")
	}
	records := []chatRecord{{Dir: "dsh-file-use", At: time.Now().UnixMilli(), RequestID: id}}
	if err := appendChatRecords(stage.logPath, records); err != nil {
		return err
	}
	return s.applyChatRecords(ctx, stage, records)
}

func validDSHFileChange(input protocol.DSHFileChange) bool {
	if strings.TrimSpace(input.Path) == "" || len(input.Path) > 32768 || strings.ContainsRune(input.Path, 0) {
		return false
	}
	switch input.SandboxPermissions {
	case "", "workspace-write":
	case "danger-full-access":
		if strings.TrimSpace(input.Justification) == "" || textLength(input.Justification) > 2000 {
			return false
		}
	default:
		return false
	}
	if input.Content != nil {
		return input.OldText == nil && input.NewText == nil && len(*input.Content) <= filePreviewBytes &&
			!strings.ContainsRune(*input.Content, 0)
	}
	return input.OldText != nil && input.NewText != nil && *input.OldText != "" && *input.OldText != *input.NewText &&
		len(*input.OldText) <= filePreviewBytes && len(*input.NewText) <= filePreviewBytes &&
		!strings.ContainsRune(*input.NewText, 0)
}

func dshFileTarget(conversation store.Conversation, references []string, base *knowledgeBase, path string, bypass bool) (string, string, error) {
	if !filepath.IsAbs(path) {
		if filepath.VolumeName(path) != "" {
			return "", "", invalid("a drive-relative DSH file path is ambiguous")
		}
		path = filepath.Join(conversation.WorkspacePath, path)
	}
	path = filepath.Clean(path)
	real, err := dshRealPath(path)
	if err != nil {
		return "", "", protocol.Reject("file-unwritable", "cannot resolve the file: "+path)
	}
	for _, reference := range references {
		canonical, err := dshRealPath(reference)
		if err != nil {
			return "", "", protocol.Reject("file-readonly", "cannot verify the protected directory: "+reference)
		}
		if scope, _ := fileLocation(path, []string{reference, canonical}); scope != nil {
			return "", "", protocol.Reject("file-readonly", "DSH cannot edit a reference directory: "+path)
		}
		if scope, _ := fileLocation(real, []string{reference, canonical}); scope != nil {
			return "", "", protocol.Reject("file-readonly", "DSH cannot edit a reference directory: "+path)
		}
	}
	roots, err := dshWritableRoots(conversation, base)
	if err != nil {
		return "", "", err
	}
	root, relative := fileLocation(real, roots)
	if root != nil && *relative != "." {
		return real, *root, nil
	}
	if bypass && root == nil {
		return real, filepath.VolumeName(real) + string(filepath.Separator), nil
	}
	return "", "", protocol.Reject("file-outside-project", "DSH can only edit files inside the conversation's projects: "+path)
}

func dshWritableRoots(conversation store.Conversation, base *knowledgeBase) ([]string, error) {
	var projects []string
	if err := json.Unmarshal(conversation.ProjectPaths, &projects); err != nil {
		return nil, err
	}
	projects = append(projects, conversation.WorkspacePath)
	if base != nil && base.Write {
		projects = append(projects, base.Path)
	}
	roots := make([]string, 0, len(projects))
	for _, project := range projects {
		if canonical, err := dshExistingPath(project); err == nil {
			roots = append(roots, canonical)
		}
	}
	return roots, nil
}

// Resolve the longest existing ancestor, so creation follows the same policy
// as an edit. A dangling symlink is a failed resolution, never a new file.
func dshRealPath(path string) (string, error) {
	real, err := dshExistingPath(path)
	if !errors.Is(err, fs.ErrNotExist) {
		return real, err
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return "", fs.ErrInvalid
	}
	parent := filepath.Dir(path)
	if parent == path {
		return "", err
	}
	real, err = dshRealPath(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(real, filepath.Base(path)), nil
}

// Open each resolved directory by handle and disallow a changed symlink
// before entering it. The final replacement is relative to the pinned parent.
func openDSHFileParent(scope, path string, create bool) (*os.Root, error) {
	relative, err := filepath.Rel(scope, path)
	if err != nil || relative != "." && !filepath.IsLocal(relative) {
		return nil, fs.ErrInvalid
	}
	expected, err := os.Lstat(scope)
	if err != nil || !expected.IsDir() {
		return nil, fs.ErrInvalid
	}
	root, err := os.OpenRoot(scope)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(expected, opened) {
		_ = root.Close()
		return nil, fs.ErrInvalid
	}
	if relative == "." {
		return root, nil
	}
	for component := range strings.SplitSeq(relative, string(filepath.Separator)) {
		info, err := root.Lstat(component)
		if errors.Is(err, fs.ErrNotExist) && create {
			err = root.Mkdir(component, 0777)
			if err == nil || errors.Is(err, fs.ErrExist) {
				info, err = root.Lstat(component)
			}
		}
		if err != nil || !info.IsDir() {
			_ = root.Close()
			return nil, fs.ErrInvalid
		}
		child, err := root.OpenRoot(component)
		_ = root.Close()
		if err != nil {
			return nil, err
		}
		opened, err := child.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			_ = child.Close()
			return nil, fs.ErrInvalid
		}
		root = child
	}
	return root, nil
}

func changeDSHTextFile(ctx context.Context, root *os.Root, name string, input protocol.DSHFileChange) (int, error) {
	info, err := root.Lstat(name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) || info != nil && !info.Mode().IsRegular() {
		return 0, protocol.Reject("file-unwritable", "DSH can only change regular files")
	}
	var content string
	replaced := 0
	if input.Content != nil {
		content = *input.Content
	} else {
		if info == nil {
			return 0, protocol.Reject("file-unreadable", "the file to edit does not exist")
		}
		old, err := readDSHEditSource(root, name, info)
		if err != nil {
			return 0, err
		}
		replaced = strings.Count(old, *input.OldText)
		if replaced == 0 || replaced != 1 && !input.ReplaceAll {
			return 0, protocol.Reject("file-edit-match", "the search text must match exactly once unless replace_all is set")
		}
		if len(old)+replaced*(len(*input.NewText)-len(*input.OldText)) > filePreviewBytes {
			return 0, protocol.Reject("file-too-large", "the updated file exceeds 2 MiB")
		}
		content = strings.ReplaceAll(old, *input.OldText, *input.NewText)
	}
	return replaced, replaceWorkspaceTextFile(ctx, root, name, info, content)
}

func replaceWorkspaceTextFile(ctx context.Context, root *os.Root, name string, info fs.FileInfo, content string) error {
	temp := ".helico-edit-" + uuid.NewString()
	file, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0666)
	if err != nil {
		return err
	}
	defer root.Remove(temp)
	_, writeErr := file.WriteString(content)
	if writeErr == nil && info != nil {
		writeErr = file.Chmod(info.Mode().Perm())
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := root.Lstat(name)
	matches := info == nil && errors.Is(err, fs.ErrNotExist) ||
		info != nil && err == nil && os.SameFile(info, current) && info.ModTime() == current.ModTime() && info.Size() == current.Size()
	if !matches {
		return protocol.Reject("file-conflict", "the file changed during the edit")
	}
	return root.Rename(temp, name)
}

func readDSHEditSource(root *os.Root, name string, info fs.FileInfo) (string, error) {
	file, err := root.OpenFile(name, os.O_RDONLY|nonblockingFile, 0)
	if err != nil {
		return "", err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return "", protocol.Reject("file-conflict", "the file changed before the DSH edit")
	}
	data, err := io.ReadAll(io.LimitReader(file, filePreviewBytes+1))
	if err != nil || len(data) > filePreviewBytes || !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return "", protocol.Reject("file-unreadable", "DSH can only edit UTF-8 text files up to 2 MiB")
	}
	return string(data), nil
}
