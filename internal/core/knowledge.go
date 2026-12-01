package core

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"helico/internal/agents/claude"
	"helico/internal/agents/cli"
	"helico/internal/fileops"
	"helico/internal/protocol"
	"helico/internal/store"
)

type knowledgeBase struct {
	Path  string `json:"path"`
	Write bool   `json:"write"`
	Kind  string `json:"kind,omitempty"`
}

type knowledgeFolder struct {
	Vault     bool     `json:"vault"`
	SkillDirs []string `json:"skillDirs"`
}

type knowledgeVault struct {
	Path      string   `json:"path"`
	Name      string   `json:"name"`
	Open      bool     `json:"open"`
	SkillDirs []string `json:"skillDirs"`
}

func parseKnowledgeBase(raw json.RawMessage) (*knowledgeBase, bool) {
	if string(raw) == "null" {
		return nil, true
	}
	var input struct {
		Path  string
		Write *bool
		Kind  json.RawMessage
	}
	if json.Unmarshal(raw, &input) != nil || input.Path == "" || input.Write == nil {
		return nil, false
	}
	base := knowledgeBase{Path: input.Path, Write: *input.Write}
	if input.Kind != nil && (json.Unmarshal(input.Kind, &base.Kind) != nil || base.Kind != "markdown" && base.Kind != "obsidian") {
		return nil, false
	}
	return &base, true
}

func inspectKnowledgeFolder(path string) knowledgeFolder {
	folder := knowledgeFolder{SkillDirs: []string{}}
	_, err := os.Stat(filepath.Join(path, ".obsidian"))
	folder.Vault = err == nil
	for _, dir := range []string{".claude/skills", ".agents/skills"} {
		if _, err := os.Stat(filepath.Join(path, filepath.FromSlash(dir))); err == nil {
			folder.SkillDirs = append(folder.SkillDirs, dir)
		}
	}
	return folder
}

func obsidianRegistryFile(goos, home, appData, xdgConfig string) string {
	switch goos {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "obsidian", "obsidian.json")
	case "windows":
		if appData == "" {
			return ""
		}
		return filepath.Join(appData, "obsidian", "obsidian.json")
	default:
		if xdgConfig == "" {
			xdgConfig = filepath.Join(home, ".config")
		}
		return filepath.Join(xdgConfig, "obsidian", "obsidian.json")
	}
}

func readObsidianVaults(path string) []knowledgeVault {
	vaults := []knowledgeVault{}
	if path == "" {
		return vaults
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return vaults
	}
	var registry struct{ Vaults json.RawMessage }
	if json.Unmarshal(data, &registry) != nil {
		return vaults
	}
	type entry struct {
		Path *string
		Open json.RawMessage
		TS   json.RawMessage
	}
	type listedVault struct {
		path string
		open bool
		at   float64
	}
	var entries []listedVault
	decoder := json.NewDecoder(bytes.NewReader(registry.Vaults))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return vaults
	}
	for decoder.More() {
		if _, err := decoder.Token(); err != nil {
			return vaults
		}
		var saved entry
		if decoder.Decode(&saved) != nil || saved.Path == nil || string(saved.Open) == "null" || string(saved.TS) == "null" {
			return vaults
		}
		row := listedVault{path: *saved.Path}
		if saved.Open != nil && json.Unmarshal(saved.Open, &row.open) != nil ||
			saved.TS != nil && json.Unmarshal(saved.TS, &row.at) != nil {
			return vaults
		}
		entries = append(entries, row)
	}
	slices.SortStableFunc(entries, func(left, right listedVault) int {
		switch {
		case left.open && !right.open, left.open == right.open && left.at > right.at:
			return -1
		case left.open != right.open, left.at < right.at:
			return 1
		default:
			return 0
		}
	})
	for _, entry := range entries {
		if fileops.IsDirectory(entry.path) {
			vaults = append(vaults, knowledgeVault{Path: entry.path, Name: filepath.Base(entry.path),
				Open: entry.open, SkillDirs: inspectKnowledgeFolder(entry.path).SkillDirs})
		}
	}
	return vaults
}

func (s *Server) knowledgeCall(method string, raw json.RawMessage) (any, error) {
	if method == "knowledge.vaults" {
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
		path := obsidianRegistryFile(runtime.GOOS, s.home, os.Getenv("APPDATA"), os.Getenv("XDG_CONFIG_HOME"))
		return readObsidianVaults(path), nil
	}
	var issues taskParamIssues
	fields := issues.params(raw)
	if fields == nil {
		return nil, issues.err()
	}
	path := issues.text(fields["path"], []any{"path"}, 1, 32768, false)
	if err := issues.err(); err != nil {
		return nil, err
	}
	return inspectKnowledgeFolder(*path), nil
}

func (s *Server) stageKnowledgeBase(launch store.ChatLaunch) *knowledgeBase {
	if launch.ChannelInstructions != "" || len(launch.Channel) != 0 && string(launch.Channel) != "null" {
		return nil
	}
	settings, _, err := loadChatSettings(filepath.Join(s.dataHome, "chat-settings.json"))
	base := settings.KnowledgeBase
	if err != nil || base == nil || !fileops.IsDirectory(base.Path) || slices.ContainsFunc(launch.Projects, func(project string) bool {
		return fileops.SameDirectory(project, base.Path)
	}) {
		return nil
	}
	copy := *base
	copy.Write = base.Write && !launch.PlanOnly && !launch.WorkspaceReadOnly &&
		!slices.ContainsFunc(launch.References, func(reference string) bool {
			_, inside := withinDirectory(reference, base.Path)
			return inside || fileops.SameDirectory(reference, base.Path) || pathRelativeToCheckout(reference, base.Path) != ""
		})
	if _, valid := claude.RulePath(base.Path); launch.Agent == "claude" && !copy.Write && !valid {
		return nil
	}
	switch launch.Agent {
	case "", "codex", "claude", "opencode", "dsh", "pi", "cursor":
		return &copy
	case "gemini", "kimi":
		if copy.Write || vaultMountProgram() != "" {
			return &copy
		}
	case "codebuddy", "zcode", "codearts":
		// The vendor can run some edits before asking the client for approval.
		// Include these directories only when the stage can grant write access.
		if copy.Write {
			return &copy
		}
	}
	return nil
}

func vaultMountProgram() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	return cli.Find("bwrap", filepath.SplitList(os.Getenv("PATH")))
}

func mountReadOnlyVault(program string, args []string, directory string) (string, []string, error) {
	mount := vaultMountProgram()
	if mount == "" {
		return "", nil, protocol.Reject("knowledge-permissions-unavailable", "没有可用的知识库只读挂载工具")
	}
	canonical, err := dshExistingPath(directory)
	if err != nil {
		return "", nil, err
	}
	options := []string{"--bind", "/", "/", "--ro-bind", canonical, canonical, "--die-with-parent", "--", program}
	return mount, append(options, args...), nil
}

func (c *chatDriver) withKnowledgeNote(text string) string {
	if c.turns == 0 && c.knowledge != nil {
		return c.knowledge.note() + "\n\n" + text
	}
	return text
}

func (s *Server) checkNativeKnowledgeScope(ctx context.Context, launch store.ChatLaunch, session string, base *knowledgeBase) error {
	stages, err := s.db.Stages(ctx, launch.ConversationID)
	if err != nil {
		return err
	}
	var previous *knowledgeBase
	for i := len(stages) - 1; i >= 0; i-- {
		stage := stages[i]
		if stage.Agent != launch.Agent || derefText(stage.ProviderSessionID) != session {
			continue
		}
		err = visitChatLog(s.chatLog(launch.ConversationID, stage.ID), func(record chatRecord) {
			if record.Dir == "knowledge" {
				previous, _ = parseKnowledgeBase(json.RawMessage(record.Value))
			}
		})
		if err != nil {
			return err
		}
		break
	}
	if previous == nil && base == nil || previous != nil && base != nil &&
		previous.Write == base.Write && fileops.SameDirectory(previous.Path, base.Path) {
		return nil
	}
	return protocol.Reject("chat-session-lost", "知识库授权已变更，需要将会话移交到新阶段")
}

func (base knowledgeBase) note() string {
	name, format := "Obsidian", "使用 Obsidian Markdown（双链、frontmatter）。"
	if base.Kind == "markdown" {
		name, format = "Markdown", "使用普通 Markdown 与相对路径链接，遵循已有笔记格式。"
	}
	permissions := "本会话只能读取知识库。"
	if base.Write {
		permissions = "仅在用户要求时写入。用户明确要求修改已有笔记时可以改，否则只新建或追加。保留现有文件名和目录结构。"
	}
	return "用户的 " + name + " 知识库在 " + base.Path + "。\n" + permissions + format
}
