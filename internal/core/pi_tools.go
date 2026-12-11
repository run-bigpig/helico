package core

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"helico/internal/mcp"
	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) lockPiToolStage(ctx context.Context, c *client) (store.Conversation, *chatSession, error) {
	if c == nil || c.piTools.Load() == nil {
		return store.Conversation{}, nil, protocol.Reject("pi-tool-scope", "Pi tools require a scoped connection")
	}
	conversation, stage, err := s.lochelicoToolStage(ctx, c.piTools.Load(), "pi")
	if err != nil {
		return conversation, nil, err
	}
	if stage != nil {
		if stage.chat.pi != nil && stage.chat.pi.managedTools && stage.chat.turnRef != "" && !stage.chat.pi.interrupted {
			return conversation, stage, nil
		}
		stage.mu.Unlock()
	}
	return conversation, nil, protocol.Reject("chat-not-running", "the Pi turn has ended")
}

func piToolMode(conversation store.Conversation, stage *chatSession) string {
	if conversation.PlanOnly || conversation.WorkspaceReadOnly || discussionModeRestrictsTools(conversation) {
		return "readOnly"
	}
	return stage.chat.permission
}

func (s *Server) authorizePiMCP(ctx context.Context, c *client, raw json.RawMessage) error {
	var call protocol.DSHMCPCall
	if json.Unmarshal(raw, &call) != nil || call.Server != "helico" && !mcp.ValidServerName(call.Server) ||
		call.Tool == "" || len(call.Tool) > 128 {
		return invalid("invalid Pi MCP tool call")
	}
	conversation, stage, err := s.lockPiToolStage(ctx, c)
	if err != nil {
		return err
	}
	defer stage.mu.Unlock()
	switch piToolMode(conversation, stage) {
	case "plan", "readOnly":
		if call.Server == "helico" && slices.Contains(helicoMCPReadTools, call.Tool) {
			return nil
		}
		return protocol.Reject("mcp-readonly", "this MCP tool is unavailable in Pi read-only and planning modes")
	case "ask", "acceptEdits", "bypass":
		if call.Server == "helico" {
			return nil
		}
	default:
		return protocol.Reject("mcp-readonly", "this Pi tool is unavailable in the current mode")
	}
	var profile struct{ MCPServers *[]string }
	if err := json.Unmarshal(conversation.Profile, &profile); err != nil {
		return err
	}
	servers, err := s.mcpServers.List()
	if err != nil {
		return err
	}
	if (profile.MCPServers == nil || slices.Contains(*profile.MCPServers, call.Server)) &&
		slices.ContainsFunc(servers, func(server mcp.Server) bool {
			return server.Name == call.Server && server.Enabled && slices.Contains(server.Agents, "pi")
		}) {
		return nil
	}
	return protocol.Reject("mcp-unavailable", "this MCP server is unavailable in the current Pi conversation")
}

func (s *Server) piChangeFile(ctx context.Context, c *client, raw json.RawMessage) (protocol.DSHFileResult, error) {
	var input protocol.PiFileChange
	if json.Unmarshal(raw, &input) != nil || strings.TrimSpace(input.Path) == "" || len(input.Path) > 32768 ||
		strings.ContainsRune(input.Path, 0) || (input.Content != nil) == (len(input.Edits) > 0) ||
		len(input.Edits) > 100 || input.Content != nil && (len(*input.Content) > filePreviewBytes || strings.ContainsRune(*input.Content, 0)) {
		return protocol.DSHFileResult{}, invalid("invalid Pi file change")
	}
	for _, edit := range input.Edits {
		if edit.Old == nil || edit.New == nil || *edit.Old == "" || len(*edit.Old) > filePreviewBytes ||
			len(*edit.New) > filePreviewBytes || strings.ContainsRune(*edit.New, 0) {
			return protocol.DSHFileResult{}, invalid("invalid Pi edit")
		}
	}
	conversation, stage, err := s.lockPiToolStage(ctx, c)
	if err != nil {
		return protocol.DSHFileResult{}, err
	}
	defer stage.mu.Unlock()
	mode := piToolMode(conversation, stage)
	if !slices.Contains([]string{"ask", "acceptEdits", "bypass"}, mode) {
		return protocol.DSHFileResult{}, protocol.Reject("file-readonly", "Pi cannot change files in read-only and planning modes")
	}
	s.fileWrites.Lock()
	defer s.fileWrites.Unlock()
	if err := ctx.Err(); err != nil {
		return protocol.DSHFileResult{}, err
	}
	input.Path = strings.TrimPrefix(input.Path, "@")
	if input.Path == "~" {
		input.Path = s.home
	} else if relative, found := strings.CutPrefix(filepath.ToSlash(input.Path), "~/"); found {
		input.Path = filepath.Join(s.home, filepath.FromSlash(relative))
	}
	path, root, err := dshFileTarget(conversation, stage.chat.references, stage.chat.knowledge, input.Path, mode != "acceptEdits")
	if err != nil {
		return protocol.DSHFileResult{}, err
	}
	if input.Content != nil {
		return changeWorkspaceTextFile(ctx, root, path, protocol.DSHFileChange{Path: input.Path, Content: input.Content})
	}
	parent, err := openDSHFileParent(root, filepath.Dir(path), false)
	if err != nil {
		return protocol.DSHFileResult{}, protocol.Reject("file-unreadable", "cannot open the file's directory: "+input.Path)
	}
	defer parent.Close()
	name := filepath.Base(path)
	info, err := parent.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return protocol.DSHFileResult{}, protocol.Reject("file-unreadable", "Pi can only edit regular files")
	}
	content, err := readDSHEditSource(parent, name, info)
	if err != nil {
		return protocol.DSHFileResult{}, err
	}
	content, err = applyPiTextEdits(content, input.Edits)
	if err != nil {
		return protocol.DSHFileResult{}, err
	}
	if err := replaceWorkspaceTextFile(ctx, parent, name, info, content); err != nil {
		return protocol.DSHFileResult{}, err
	}
	return protocol.DSHFileResult{Path: path, Replaced: len(input.Edits)}, nil
}

type piReplacement struct {
	start, end int
	text       string
}

var piTextPunctuation = strings.NewReplacer(
	"‘", "'", "’", "'", "‚", "'", "‛", "'",
	"“", "\"", "”", "\"", "„", "\"", "‟", "\"",
	"‐", "-", "‑", "-", "‒", "-", "–", "-", "—", "-", "―", "-", "−", "-",
)

func piMatchText(text string) string {
	lines := strings.Split(norm.NFKC.String(text), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRightFunc(line, unicode.IsSpace)
	}
	return piTextPunctuation.Replace(strings.Join(lines, "\n"))
}

func piNormalizeLines(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
}

func applyPiTextEdits(source string, edits []protocol.PiTextEdit) (string, error) {
	body, bom := strings.CutPrefix(source, "\uFEFF")
	firstNewline := strings.IndexByte(body, '\n')
	crlf := firstNewline > 0 && body[firstNewline-1] == '\r'
	body = piNormalizeLines(body)
	fuzzy := piMatchText(body)
	base := body
	for _, edit := range edits {
		if !strings.Contains(body, piNormalizeLines(*edit.Old)) {
			base = fuzzy
			break
		}
	}
	replacements := make([]piReplacement, 0, len(edits))
	for _, edit := range edits {
		old := piNormalizeLines(*edit.Old)
		normalized := piMatchText(old)
		if base != body && !strings.Contains(base, old) {
			old = normalized
		}
		start := strings.Index(base, old)
		if start < 0 || old == "" || strings.Count(fuzzy, normalized) > 1 {
			return "", protocol.Reject("file-edit-match", "each Pi edit must match exactly once in the original file")
		}
		replacements = append(replacements, piReplacement{start, start + len(old), piNormalizeLines(*edit.New)})
	}
	slices.SortFunc(replacements, func(a, b piReplacement) int { return cmp.Compare(a.start, b.start) })
	for i := 1; i < len(replacements); i++ {
		if replacements[i].start < replacements[i-1].end {
			return "", protocol.Reject("file-edit-match", "Pi edits cannot overlap")
		}
	}
	var result strings.Builder
	if base == body {
		writePiReplacements(&result, body, 0, len(body), replacements)
	} else {
		// Matching can normalize a whole line. Copy untouched lines from the
		// original so whitespace and punctuation outside edits stay intact.
		original := strings.SplitAfter(body, "\n")
		starts := []int{0}
		for i := range len(base) {
			if base[i] == '\n' {
				starts = append(starts, i+1)
			}
		}
		starts = append(starts, len(base))
		line := 0
		for len(replacements) > 0 {
			first := sort.SearchInts(starts, replacements[0].start+1) - 1
			last := sort.SearchInts(starts, replacements[0].end)
			count := 1
			for count < len(replacements) && replacements[count].start < starts[last] {
				last = max(last, sort.SearchInts(starts, replacements[count].end))
				count++
			}
			for _, text := range original[line:first] {
				result.WriteString(text)
			}
			writePiReplacements(&result, base, starts[first], starts[last], replacements[:count])
			line, replacements = last, replacements[count:]
		}
		for _, text := range original[line:] {
			result.WriteString(text)
		}
	}
	text := result.String()
	if text == body {
		return "", protocol.Reject("file-edit-match", "the Pi edits did not change the file")
	}
	if crlf {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	if bom {
		text = "\uFEFF" + text
	}
	if len(text) > filePreviewBytes {
		return "", protocol.Reject("file-too-large", "the updated file exceeds 2 MiB")
	}
	return text, nil
}

func writePiReplacements(result *strings.Builder, source string, start, end int, edits []piReplacement) {
	for _, edit := range edits {
		result.WriteString(source[start:edit.start])
		result.WriteString(edit.text)
		start = edit.end
	}
	result.WriteString(source[start:end])
}

func (s *Server) piCommandScope(ctx context.Context, c *client, raw json.RawMessage) (protocol.DSHCommandScope, error) {
	var input struct{ Command string }
	if json.Unmarshal(raw, &input) != nil || strings.TrimSpace(input.Command) == "" ||
		len(input.Command) > 100000 || strings.ContainsRune(input.Command, 0) {
		return protocol.DSHCommandScope{}, invalid("invalid Pi command")
	}
	conversation, stage, err := s.lockPiToolStage(ctx, c)
	if err != nil {
		return protocol.DSHCommandScope{}, err
	}
	defer stage.mu.Unlock()
	workdir, err := dshExistingPath(conversation.WorkspacePath)
	if err != nil {
		return protocol.DSHCommandScope{}, protocol.Reject("command-workdir", "cannot resolve the Pi workspace")
	}
	if info, err := os.Stat(workdir); err != nil || !info.IsDir() {
		return protocol.DSHCommandScope{}, protocol.Reject("command-workdir", "the Pi workspace must be a directory")
	}
	scope := protocol.DSHCommandScope{Workdir: workdir}
	switch piToolMode(conversation, stage) {
	case "readOnly", "plan":
		if !piReadCommand(input.Command) {
			return scope, protocol.Reject("command-readonly", "this Pi mode only allows simple read-only commands")
		}
		scope.Mode = "read-only"
		return scope, nil
	case "ask", "acceptEdits", "bypass":
		if len(stage.chat.references) == 0 {
			scope.Mode = "danger-full-access"
			return scope, nil
		}
	default:
		return scope, protocol.Reject("command-readonly", "Pi commands are unavailable in this mode")
	}
	for _, reference := range stage.chat.references {
		canonical, err := dshRealPath(reference)
		if err != nil {
			return scope, protocol.Reject("command-readonly", "cannot verify a protected directory")
		}
		if inside, _ := fileLocation(workdir, []string{canonical}); inside != nil {
			return scope, protocol.Reject("command-readonly", "the Pi workspace is inside a protected directory")
		}
		if inside, _ := fileLocation(canonical, []string{workdir}); inside != nil {
			return scope, protocol.Reject("command-readonly", "the Pi workspace contains a protected directory")
		}
	}
	if filepath.Dir(workdir) == workdir {
		return scope, protocol.Reject("command-readonly", "cannot use a volume root as the writable Pi workspace")
	}
	scope.Mode, scope.Root = "workspace-write", workdir
	return scope, nil
}

func piReadCommand(command string) bool {
	if dshReadCommand("bash", command) {
		return true
	}
	if strings.ContainsAny(command, ";&|<>`$\r\n()\\") {
		return false
	}
	words := strings.Fields(command)
	if slices.Equal(words, []string{"git", "branch"}) {
		return true
	}
	return len(words) != 0 && words[0] == "find" && !slices.ContainsFunc(words[1:], func(word string) bool {
		return slices.Contains([]string{"-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls"}, word)
	})
}
