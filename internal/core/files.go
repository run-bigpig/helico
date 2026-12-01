package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"helico/internal/protocol"
)

const filePreviewBytes = 2 * 1024 * 1024

type fileInput struct {
	ConversationID string
	Roots          []string
	Path           string
	Text           *string
	ExpectedMtime  *float64 `json:"expectedMtimeMs"`
}

type resolvedFile struct {
	Path     string  `json:"path"`
	Root     *string `json:"root"`
	Relative *string `json:"relative"`
	Kind     string  `json:"kind"`
}

type directoryEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Kind    string `json:"kind"`
	Symlink bool   `json:"symlink"`
}

func (s *Server) fileCall(ctx context.Context, method string, params json.RawMessage) (any, error) {
	var issues taskParamIssues
	fields := issues.params(params)
	if fields == nil {
		return nil, issues.err()
	}
	var input fileInput
	if value := fields["conversationId"]; len(value) > 0 {
		input.ConversationID = issues.format(value, []any{"conversationId"}, taskParamUUID, "uuid")
	}
	if value := fields["roots"]; len(value) > 0 {
		input.Roots = parseQueryRoots(value, 32768, &issues)
	}
	path := issues.text(fields["path"], []any{"path"}, 1, 32768, false)
	if method == "files.write" {
		input.Text = issues.text(fields["text"], []any{"text"}, 0, filePreviewBytes, false)
		if value := fields["expectedMtimeMs"]; taskParamType(value) != "null" {
			if mtime, ok := issues.number(value, []any{"expectedMtimeMs"}); ok {
				input.ExpectedMtime = &mtime
			}
		}
	}
	if err := issues.err(); err != nil {
		return nil, err
	}
	input.Path = *path
	if strings.ContainsRune(input.Path, 0) {
		return nil, invalid("invalid file request")
	}
	roots, err := s.fileRoots(ctx, input)
	if err != nil {
		return nil, err
	}
	switch method {
	case "files.resolve":
		return s.resolveFile(ctx, roots, input.Path)
	case "files.read":
		if !filepath.IsAbs(input.Path) {
			return nil, protocol.Reject("file-path-invalid", "读取文件需要绝对路径")
		}
		s.fileWrites.RLock()
		defer s.fileWrites.RUnlock()
		return readFile(input.Path), nil
	case "files.write":
		s.fileWrites.Lock()
		defer s.fileWrites.Unlock()
		return writeFile(roots, input)
	default:
		return listFolder(roots, input.Path)
	}
}

func parseQueryRoots(raw json.RawMessage, maxLength int, issues *taskParamIssues) []string {
	var roots []string
	issues.array(raw, "roots", 1, 20, func(item json.RawMessage, index int) {
		if root := issues.text(item, []any{"roots", index}, 1, maxLength, false); root != nil {
			roots = append(roots, *root)
		}
	})
	return roots
}

func (s *Server) fileRoots(ctx context.Context, input fileInput) ([]string, error) {
	if input.ConversationID != "" {
		conversation, err := s.db.Conversation(ctx, input.ConversationID)
		if err != nil {
			return nil, err
		}
		var projects []string
		if err := json.Unmarshal(conversation.ProjectPaths, &projects); err != nil {
			return nil, err
		}
		if len(projects) == 0 {
			projects = []string{conversation.WorkspacePath}
		}
		return projects, nil
	}
	if len(input.Roots) == 0 {
		return nil, protocol.Reject("file-scope-missing", "需要会话或项目目录")
	}
	for i, root := range input.Roots {
		if !filepath.IsAbs(root) || strings.ContainsRune(root, 0) {
			return nil, protocol.Reject("file-path-invalid", "项目目录需要绝对路径")
		}
		input.Roots[i] = filepath.Clean(root)
	}
	return input.Roots, nil
}

func fileLocation(path string, roots []string) (*string, *string) {
	var best, relative string
	for _, root := range roots {
		rel, err := filepath.Rel(root, path)
		if err == nil && (rel == "." || filepath.IsLocal(rel)) && len(root) > len(best) {
			best, relative = root, rel
		}
	}
	return optionalText(best), optionalText(relative)
}

func fileMissing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

func (s *Server) resolveFile(ctx context.Context, roots []string, name string) (*resolvedFile, error) {
	path := name
	if name == "~" || strings.HasPrefix(name, "~/") || strings.HasPrefix(name, `~\`) {
		path = filepath.Join(s.home, name[min(len(name), 2):])
	}
	absolute := filepath.IsAbs(path)
	candidates := []string{filepath.Clean(path)}
	if !absolute {
		candidates = make([]string, 0, len(roots))
		for _, root := range roots {
			candidates = append(candidates, filepath.Join(root, path))
		}
	}
	inspect := func(paths []string) (*resolvedFile, error) {
		for _, path := range paths {
			info, err := os.Stat(path)
			if fileMissing(err) {
				continue
			}
			if err != nil {
				return nil, protocol.Reject("file-unreadable", "无法访问文件："+path)
			}
			kind := fileKind(info)
			if kind != "other" {
				root, relative := fileLocation(path, roots)
				return &resolvedFile{Path: path, Root: root, Relative: relative, Kind: kind}, nil
			}
		}
		return nil, nil
	}
	file, err := inspect(candidates)
	if file != nil || err != nil || absolute || path != name {
		return file, err
	}
	return inspect(findProjectFiles(ctx, roots, name))
}

func fileKind(info fs.FileInfo) string {
	switch {
	case info.IsDir():
		return "directory"
	case info.Mode().IsRegular():
		return "file"
	default:
		return "other"
	}
}

func readFile(path string) map[string]any {
	unavailable := func(reason string) map[string]any { return map[string]any{"kind": "unavailable", "reason": reason} }
	statFailure := func(err error) map[string]any {
		if fileMissing(err) {
			return unavailable("not-found")
		}
		return unavailable("unreadable")
	}
	info, err := os.Stat(path)
	if err != nil {
		return statFailure(err)
	}
	if info.IsDir() {
		return unavailable("is-directory")
	}
	if !info.Mode().IsRegular() {
		return unavailable("binary")
	}
	if info.Size() > filePreviewBytes {
		return unavailable("too-large")
	}
	file, err := os.OpenFile(path, os.O_RDONLY|nonblockingFile, 0)
	if err != nil {
		return statFailure(err)
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return statFailure(err)
	}
	if opened.IsDir() {
		return unavailable("is-directory")
	}
	if !opened.Mode().IsRegular() {
		return unavailable("binary")
	}
	data, err := io.ReadAll(io.LimitReader(file, filePreviewBytes+1))
	if err != nil {
		return statFailure(err)
	}
	if len(data) > filePreviewBytes {
		return unavailable("too-large")
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return unavailable("binary")
	}
	return map[string]any{"kind": "text", "text": string(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})), "mtimeMs": fileMtime(opened)}
}

func listFolder(roots []string, path string) (any, error) {
	const maxEntries = 5000
	root, _ := fileLocation(filepath.Clean(path), roots)
	if !filepath.IsAbs(path) || root == nil {
		return nil, protocol.Reject("file-path-invalid", "只能列出项目里的目录")
	}
	found, err := os.ReadDir(path)
	if err != nil {
		return nil, protocol.Reject("file-unreadable", "无法读取目录："+path)
	}
	entries := make([]directoryEntry, 0, len(found))
	for _, entry := range found {
		if entry.Name() == ".git" {
			continue
		}
		child := filepath.Join(path, entry.Name())
		kind := "other"
		link := entry.Type()&fs.ModeSymlink != 0
		switch {
		case link:
			if info, err := os.Stat(child); err == nil {
				kind = fileKind(info)
			}
		case entry.IsDir():
			kind = "directory"
		case entry.Type().IsRegular():
			kind = "file"
		}
		entries = append(entries, directoryEntry{entry.Name(), child, kind, link})
	}
	compareNames, closeNames := directoryNameComparator(collate.New(language.Und, collate.Numeric, collate.Loose).CompareString)
	defer closeNames()
	sort.SliceStable(entries, func(i, j int) bool {
		left, right := entries[i], entries[j]
		if (left.Kind == "directory") != (right.Kind == "directory") {
			return left.Kind == "directory"
		}
		return compareNames(left.Name, right.Name) < 0
	})
	return map[string]any{"entries": entries[:min(maxEntries, len(entries))], "truncated": len(entries) > maxEntries}, nil
}

func fileMtime(info fs.FileInfo) float64 {
	return float64(info.ModTime().UnixNano()) / float64(time.Millisecond)
}

func writeFile(roots []string, input fileInput) (any, error) {
	path := input.Path
	if !filepath.IsAbs(path) {
		return nil, protocol.Reject("file-path-invalid", "保存文件需要绝对路径")
	}
	if len(*input.Text) > filePreviewBytes {
		return nil, protocol.Reject("file-too-large", "文件超过 2 MiB，无法保存")
	}
	conflict := func(mtime any) map[string]any { return map[string]any{"kind": "conflict", "mtimeMs": mtime} }
	real, err := filepath.EvalSymlinks(path)
	if fileMissing(err) {
		return conflict(nil), nil
	}
	if err != nil {
		return nil, protocol.Reject("file-unreadable", "无法访问文件："+path)
	}
	var realRoots []string
	for _, root := range roots {
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			realRoots = append(realRoots, resolved)
		}
	}
	root, rel := fileLocation(real, realRoots)
	if root == nil {
		return nil, protocol.Reject("file-outside-project", "只能保存项目里的文件")
	}
	unwritable := protocol.Reject("file-unwritable", "无法写入文件："+path)
	scope, err := os.OpenRoot(*root)
	if err != nil {
		return nil, unwritable
	}
	defer scope.Close()
	file, err := scope.OpenFile(*rel, os.O_WRONLY|nonblockingFile, 0)
	if err != nil {
		return nil, unwritable
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, unwritable
	}
	if before := fileMtime(info); input.ExpectedMtime != nil && before != *input.ExpectedMtime {
		return conflict(before), nil
	}
	// In-place writes retain the file mode and any hard links.
	if _, err := file.WriteString(*input.Text); err != nil {
		return nil, err
	}
	if err := file.Truncate(int64(len(*input.Text))); err != nil {
		return nil, err
	}
	info, err = file.Stat()
	if err != nil {
		return nil, err
	}
	return map[string]any{"kind": "saved", "mtimeMs": fileMtime(info)}, nil
}

func findProjectFiles(ctx context.Context, roots []string, name string) []string {
	tail := strings.TrimLeft(strings.TrimPrefix(filepath.ToSlash(name), "./"), "/")
	found := []string{}
	if tail == "" {
		return found
	}
	seen := map[string]bool{}
	for _, root := range roots {
		listed, err := gitProjectFiles(ctx, root)
		if err != nil {
			continue
		}
		for _, entry := range listed {
			if entry == tail || strings.HasSuffix(entry, "/"+tail) {
				file := filepath.Join(root, filepath.FromSlash(entry))
				if !seen[file] {
					seen[file] = true
					found = append(found, file)
				}
			}
		}
	}
	order := collate.New(language.Und)
	sort.SliceStable(found, func(i, j int) bool {
		a, b := found[i], found[j]
		first, second := strings.Count(a, string(filepath.Separator)), strings.Count(b, string(filepath.Separator))
		if first != second {
			return first < second
		}
		if first, second := textLength(a), textLength(b); first != second {
			return first < second
		}
		return order.CompareString(a, b) < 0
	})
	return found[:min(20, len(found))]
}
