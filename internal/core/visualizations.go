package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"helico/internal/protocol"
	"helico/internal/store"
)

const maxVisualizationBytes = 5_000_000

var (
	visualizationName   = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*\.html$`)
	visualizationThread = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	threadV7            = regexp.MustCompile(`(?i)^[a-f0-9]{8}-[a-f0-9]{4}-7`)
)

func visualizationDirectory(home string, stage store.ConversationStage) string {
	if stage.ProviderSessionID == nil || !visualizationThread.MatchString(*stage.ProviderSessionID) {
		return ""
	}
	thread := *stage.ProviderSessionID
	started := stage.StartedAt
	if threadV7.MatchString(thread) {
		if stamp, err := strconv.ParseInt(strings.ReplaceAll(thread, "-", "")[:12], 16, 64); err == nil {
			started = stamp
		}
	}
	date := time.UnixMilli(started).UTC().Format("2006/01/02")
	return filepath.Join(home, "visualizations", filepath.FromSlash(date), thread)
}

func (s *Server) visualizationCall(ctx context.Context, raw json.RawMessage) (any, error) {
	var input struct{ ConversationID, StageID, Path string }
	if _, err := object(raw); err != nil || json.Unmarshal(raw, &input) != nil ||
		len(input.ConversationID) != 36 || uuid.Validate(input.ConversationID) != nil ||
		len(input.StageID) != 36 || uuid.Validate(input.StageID) != nil ||
		input.Path == "" || textLength(input.Path) > 32768 {
		return nil, invalid("invalid visualization reference")
	}
	conversation, err := s.db.Conversation(ctx, input.ConversationID)
	if err != nil {
		return nil, err
	}
	stages, err := s.db.Stages(ctx, input.ConversationID)
	if err != nil {
		return nil, err
	}
	index := slices.IndexFunc(stages, func(stage store.ConversationStage) bool { return stage.ID == input.StageID })
	if index < 0 || stages[index].Agent != "codex" {
		return nil, protocol.Reject("visualization-unsupported", "visualizations require a Codex stage")
	}
	stage := stages[index]
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		home = filepath.Join(s.home, ".codex")
	}
	escaped := strings.ReplaceAll(input.Path, "\\", "/")
	if !visualizationName.MatchString(filepath.Base(escaped)) || strings.ContainsAny(escaped, "\"\r\n\x00") ||
		slices.Contains(strings.Split(escaped, "/"), "..") {
		return nil, protocol.Reject("visualization-path-invalid", "invalid visualization path")
	}
	native := ""
	if stage.Account == nil {
		native = visualizationDirectory(home, stage)
	}
	file := input.Path
	if !filepath.IsAbs(file) {
		if native == "" || strings.ContainsRune(escaped, '/') {
			return nil, protocol.Reject("visualization-path-invalid", "relative visualization paths require a Codex thread")
		}
		file = filepath.Join(native, file)
	}
	if filepath.Clean(file) != file {
		return nil, protocol.Reject("visualization-path-invalid", "invalid visualization path")
	}
	roots := []string{conversation.WorkspacePath}
	for _, jsonPaths := range []json.RawMessage{conversation.ProjectPaths, conversation.ReferencePaths} {
		var paths []string
		if err := json.Unmarshal(jsonPaths, &paths); err == nil {
			roots = append(roots, paths...)
		}
	}
	if native != "" {
		roots = append(roots, native)
	}
	root, relative := fileLocation(file, roots)
	if root == nil {
		return nil, protocol.Reject("visualization-outside-workspace", "visualization is outside the conversation workspace")
	}
	if *root == native {
		root = &home
		relativePath, err := filepath.Rel(home, file)
		if err != nil || !filepath.IsLocal(relativePath) {
			return nil, protocol.Reject("visualization-path-invalid", "invalid Codex visualization path")
		}
		relative = &relativePath
	}
	return readVisualization(*root, *relative, file)
}

func readVisualization(directory, relative, display string) (any, error) {
	fail := func(err error) (any, error) {
		if fileMissing(err) {
			return nil, nil
		}
		return nil, protocol.Reject("visualization-unreadable", "could not read the visualization")
	}
	unsafe := func() (any, error) {
		return nil, protocol.Reject("visualization-path-invalid", "visualization must be a regular file without symbolic links")
	}
	tooLarge := func() (any, error) {
		return nil, protocol.Reject("visualization-too-large", "visualization exceeds 5 MB")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return fail(err)
	}
	defer root.Close()
	parentsValid := func() error {
		for parent := filepath.Dir(relative); parent != "."; parent = filepath.Dir(parent) {
			info, err := root.Lstat(parent)
			if err != nil {
				return err
			}
			if !info.IsDir() {
				return protocol.Reject("visualization-path-invalid", "visualization directories must be real directories")
			}
		}
		return nil
	}
	if err := parentsValid(); err != nil {
		if _, invalid := err.(*protocol.RPCError); invalid {
			return nil, err
		}
		return fail(err)
	}
	before, err := root.Lstat(relative)
	if err != nil {
		return fail(err)
	}
	if !before.Mode().IsRegular() {
		return unsafe()
	}
	if before.Size() > maxVisualizationBytes {
		return tooLarge()
	}
	file, err := root.OpenFile(relative, os.O_RDONLY|nonblockingFile, 0)
	if err != nil {
		return fail(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fail(err)
	}
	if !info.Mode().IsRegular() || !os.SameFile(info, before) {
		return unsafe()
	}
	if err := parentsValid(); err != nil {
		if _, invalid := err.(*protocol.RPCError); invalid {
			return nil, err
		}
		return fail(err)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxVisualizationBytes+1))
	if err != nil {
		return fail(err)
	}
	if len(data) > maxVisualizationBytes {
		return tooLarge()
	}
	if !utf8.Valid(data) {
		return fail(nil)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return unsafe()
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	return map[string]string{"path": display, "contents": string(data)}, nil
}
