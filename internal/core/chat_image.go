package core

import (
	"context"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"

	"helico/internal/attachments"
	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) chatImage(ctx context.Context, raw json.RawMessage) (attachments.Info, error) {
	var issues taskParamIssues
	fields := issues.params(raw)
	if fields == nil {
		return attachments.Info{}, issues.err()
	}
	id := issues.format(fields["id"], []any{"id"}, taskParamUUID, "uuid")
	stageID := issues.format(fields["stageId"], []any{"stageId"}, taskParamUUID, "uuid")
	itemID := issues.text(fields["itemId"], []any{"itemId"}, 1, 512, false)
	reference := issues.text(fields["path"], []any{"path"}, 1, 4096, false)
	if err := issues.err(); err != nil {
		return attachments.Info{}, err
	}
	missing := protocol.Reject("chat-image-unavailable", "image is unavailable in this conversation")
	path := chatImagePath(*reference)
	if path == "" {
		return attachments.Info{}, missing
	}
	conversation, err := s.db.Conversation(ctx, id)
	if err != nil {
		return attachments.Info{}, err
	}
	if !mobileVisibleConversation(conversation) {
		return attachments.Info{}, missing
	}
	stages, err := s.db.Stages(ctx, id)
	if err != nil {
		return attachments.Info{}, err
	}
	index := slices.IndexFunc(stages, func(stage store.ConversationStage) bool { return stage.ID == stageID })
	if index < 0 {
		return attachments.Info{}, missing
	}
	stage := stages[index]
	items, err := s.stageChatItems(ctx, stage)
	if err != nil {
		return attachments.Info{}, err
	}
	item := slices.IndexFunc(items, func(item chatItem) bool { return item["id"] == *itemID })
	if item < 0 || !chatItemReferencesImage(items[item], path) {
		return attachments.Info{}, missing
	}

	var projects []string
	if err := json.Unmarshal(conversation.ProjectPaths, &projects); err != nil {
		return attachments.Info{}, err
	}
	roots := append([]string{conversation.WorkspacePath}, projects...)
	if stage.Agent == "codex" && stage.ProviderSessionID != nil && visualizationThread.MatchString(*stage.ProviderSessionID) {
		// Codex can save an image outside the project in this thread's managed output directory.
		if data := readScopedChatImage(filepath.Join(s.cliHistoryHome("codex"), "generated_images"), path, *stage.ProviderSessionID); data != nil {
			return s.attachments.Put(ctx, data, true)
		}
	}
	for _, root := range roots {
		if err := ctx.Err(); err != nil {
			return attachments.Info{}, err
		}
		if data := readScopedChatImage(root, path, ""); data != nil {
			return s.attachments.Put(ctx, data, true)
		}
	}
	return attachments.Info{}, missing
}

func chatImagePath(reference string) string {
	if len(reference) == 0 || len(reference) > 4096 || strings.ContainsAny(reference, "\x00\r\n") {
		return ""
	}
	var path string
	if strings.HasPrefix(strings.ToLower(reference), "file:") {
		address, err := url.Parse(reference)
		if err != nil || address.User != nil || (address.Host != "" && !strings.EqualFold(address.Host, "localhost")) ||
			address.RawQuery != "" || address.Fragment != "" {
			return ""
		}
		path = address.Path
		if len(path) > 3 && path[0] == '/' && filepath.VolumeName(path[1:]) != "" {
			path = path[1:]
		}
	} else {
		path = reference
		if decoded, err := url.PathUnescape(path); err == nil {
			path = decoded
		}
		// A colon in a local path is only allowed as a drive separator.
		if strings.Contains(strings.TrimPrefix(path, filepath.VolumeName(path)), ":") ||
			strings.HasPrefix(path, "//") || strings.HasPrefix(path, `\\`) {
			return ""
		}
	}
	if strings.ContainsAny(path, "\x00\r\n") || path == "" {
		return ""
	}
	path = filepath.Clean(path)
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return path
	default:
		return ""
	}
}

func isChatPreviewTool(name string) bool {
	switch name {
	case "helico.show_preview", "mcp__helico__show_preview":
		return true
	}
	return false
}

func chatItemString(item chatItem, field string) string {
	switch value := item[field].(type) {
	case string:
		return value
	case *string:
		if value != nil {
			return *value
		}
	}
	return ""
}

func chatItemReferencesImage(item chatItem, path string) bool {
	switch item["kind"] {
	case "assistant":
		body, _ := item["text"].(string)
		return markdownReferencesImage(body, path)
	case "tool":
		if item["status"] != "done" {
			return false
		}
		name, _ := item["name"].(string)
		title, _ := item["title"].(string)
		switch name {
		case "imageGeneration", "imageView", "Read":
			return chatImagePath(title) == path
		}
		if !isChatPreviewTool(name) {
			return false
		}
		var input struct {
			Path  string
			Files []struct{ Path string }
		}
		if json.Unmarshal([]byte(chatItemString(item, "input")), &input) != nil || input.Path == "" && len(input.Files) == 0 {
			return chatImagePath(title) == path
		}
		if len(input.Files) > 0 {
			return slices.ContainsFunc(input.Files, func(file struct{ Path string }) bool { return chatImagePath(file.Path) == path })
		}
		return chatImagePath(input.Path) == path
	}
	return false
}

var chatImageMarkdown = goldmark.DefaultParser()

func markdownReferencesImage(body, path string) bool {
	if body == "" {
		return false
	}
	found := false
	_ = ast.Walk(chatImageMarkdown.Parse(text.NewReader([]byte(body))), func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		var destination []byte
		switch node := node.(type) {
		case *ast.Link:
			destination = node.Destination
		case *ast.Image:
			destination = node.Destination
		}
		if len(destination) > 0 && chatImagePath(string(destination)) == path {
			found = true
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return found
}

// Read a regular image beneath a workspace. The rooted handle also confines symlinks.
func readScopedChatImage(directory, path, thread string) []byte {
	if !filepath.IsAbs(directory) {
		return nil
	}
	relative := path
	if filepath.IsAbs(path) {
		var err error
		relative, err = filepath.Rel(directory, path)
		if err != nil {
			return nil
		}
	}
	if !filepath.IsLocal(relative) || thread != "" && (!filepath.IsAbs(path) || !strings.HasPrefix(relative, thread+string(filepath.Separator))) {
		return nil
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil
	}
	defer root.Close()
	if thread != "" {
		info, err := root.Lstat(thread)
		if err != nil || !info.IsDir() {
			return nil
		}
		threadRoot, err := root.OpenRoot(thread)
		if err != nil {
			return nil
		}
		defer threadRoot.Close()
		root = threadRoot
		relative = strings.TrimPrefix(relative, thread+string(filepath.Separator))
	}
	before, err := root.Stat(relative)
	if err != nil || !before.Mode().IsRegular() || before.Size() > attachments.MaxBytes {
		return nil
	}
	file, err := root.OpenFile(relative, os.O_RDONLY|nonblockingFile, 0)
	if err != nil {
		return nil
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(file, attachments.MaxBytes+1))
	if err != nil || len(data) == 0 || len(data) > attachments.MaxBytes {
		return nil
	}
	return data
}
