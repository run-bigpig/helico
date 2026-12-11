package core

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"helico/internal/imagegen"
	"helico/internal/managedskill"
	"helico/internal/protocol"
)

func (s *Server) initSkills(ctx context.Context) {
	s.skills = &skillsLibrary{
		root: filepath.Join(s.dataHome, "skills"),
		changed: func(repos []skillRepo) {
			s.broadcast("skills.changed", map[string]any{"repos": repos})
		},
		legacySkills: func() []skillRef {
			settings, _, err := loadChatSettings(filepath.Join(s.dataHome, "chat-settings.json"))
			if base := settings.KnowledgeBase; err == nil && base != nil && base.Write && base.Kind != "markdown" {
				return []skillRef{{Repo: "kepano-obsidian-skills", Skill: "obsidian-markdown"}}
			}
			return nil
		},
	}
	if err := s.skills.load(ctx); err != nil {
		log.Printf("Load skill library: %v", err)
	}
}

func (s *Server) skillsCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "skills.list", "skills.recommended", "skills.local":
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
		switch method {
		case "skills.list":
			return s.skills.list(), nil
		case "skills.recommended":
			return recommendedSkillRepos, nil
		default:
			return s.localSkillFolders(), nil
		}
	case "skills.readme", "skills.setActivation", "skills.remove":
		var issues taskParamIssues
		fields := issues.params(raw)
		if fields == nil {
			return nil, issues.err()
		}
		id := issues.format(fields["id"], []any{"id"}, agentProfileSkillSlug, "regex")
		var activation skillActivation
		if method == "skills.setActivation" {
			activation = issues.skillActivation(fields["activation"])
		}
		if err := issues.err(); err != nil {
			return nil, err
		}
		library := s.skills
		if method == "skills.readme" {
			text, err := library.readme(id)
			if err != nil {
				return nil, err
			}
			return map[string]any{"text": text}, nil
		}
		library.mu.Lock()
		defer library.mu.Unlock()
		index, err := library.require(id)
		if err != nil {
			return nil, err
		}
		if method == "skills.remove" {
			return terminalOK, library.remove(index)
		}
		return library.setActivation(index, activation)
	}
	fields, err := object(raw)
	if err != nil {
		return nil, invalid("expected skill parameters")
	}
	library := s.skills
	switch method {
	case "skills.search":
		var query string
		if json.Unmarshal(fields["query"], &query) != nil {
			return nil, invalid("invalid skill query")
		}
		query = strings.TrimSpace(query)
		if query == "" || textLength(query) > 200 {
			return nil, invalid("invalid skill query")
		}
		return searchSkills(ctx, http.DefaultClient, "https://skills.sh/api/search", query)
	case "skills.install":
		var address string
		if json.Unmarshal(fields["url"], &address) != nil {
			return nil, invalid("invalid skill repository URL")
		}
		address = strings.TrimSpace(address)
		if address == "" || textLength(address) > 500 {
			return nil, invalid("invalid skill repository URL")
		}
		library.mu.Lock()
		defer library.mu.Unlock()
		return library.install(ctx, address)
	}
	var id string
	if json.Unmarshal(fields["id"], &id) != nil || !agentProfileSkillSlug.MatchString(id) {
		return nil, invalid("invalid skill repository ID")
	}
	var commit string
	var allowUnavailable bool
	switch method {
	case "skills.update":
		allow := fields["allowUnavailable"]
		if json.Unmarshal(fields["commit"], &commit) != nil || !skillCommitSHA.MatchString(commit) ||
			allow != nil && (string(allow) == "null" || json.Unmarshal(allow, &allowUnavailable) != nil) {
			return nil, invalid("invalid skill update")
		}
	}
	library.mu.Lock()
	defer library.mu.Unlock()
	index, err := library.require(id)
	if err != nil {
		return nil, err
	}
	repo := library.list()[index]
	switch method {
	case "skills.checkUpdate":
		return library.checkUpdate(ctx, repo)
	case "skills.update", "skills.rollback":
		return library.move(ctx, index, commit, method == "skills.rollback", allowUnavailable)
	default:
		return nil, &protocol.RPCError{Code: -32601, Message: "method not found"}
	}
}

func (issues *taskParamIssues) skillActivation(raw json.RawMessage) skillActivation {
	fields := issues.object(raw, []any{"activation"})
	if fields == nil {
		return skillActivation{}
	}
	activation := skillActivation{
		Mode:   issues.enum(fields["mode"], []any{"activation", "mode"}, []string{"all", "selected"}),
		Skills: []string{},
	}
	issues.arrayAt(fields["skills"], []any{"activation", "skills"}, 0, 10000, func(raw json.RawMessage, index int) {
		name := issues.format(raw, []any{"activation", "skills", index}, agentProfileSkillSlug, "regex")
		activation.Skills = append(activation.Skills, name)
	})
	if agents := fields["agents"]; string(agents) != "null" {
		activation.Agents = []string{}
		issues.arrayAt(agents, []any{"activation", "agents"}, 0, 100, func(raw json.RawMessage, index int) {
			agent := issues.enum(raw, []any{"activation", "agents", index}, agentKinds)
			activation.Agents = append(activation.Agents, agent)
		})
	}
	return activation
}

func (library *skillsLibrary) readme(id string) (*string, error) {
	library.mu.Lock()
	defer library.mu.Unlock()
	if _, err := library.require(id); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(library.repoDir(id))
	if err != nil {
		return nil, nil
	}
	defer root.Close()
	info, err := root.Stat("README.md")
	if err != nil || !info.Mode().IsRegular() {
		return nil, nil
	}
	file, err := root.Open("README.md")
	if err != nil {
		return nil, nil
	}
	defer file.Close()
	const limit = 16 << 10
	data, err := io.ReadAll(io.LimitReader(file, 4*limit))
	if err != nil {
		return nil, nil
	}
	text := protocol.ClipText(string(data), limit)
	return &text, nil
}

type recommendedSkillRepo struct {
	URL         string   `json:"url"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	License     string   `json:"license"`
	Homepage    string   `json:"homepage"`
	Skills      []string `json:"skills"`
}

var recommendedSkillRepos = []recommendedSkillRepo{
	{
		URL: "https://github.com/kepano/obsidian-skills", Name: "Obsidian", License: "MIT",
		Description: "Obsidian 官方维护：Obsidian 风格的 Markdown（双链、嵌入、callout、属性）、Bases、Canvas 和命令行，可按需启用。",
		Homepage:    "https://github.com/kepano/obsidian-skills",
		Skills:      []string{"obsidian-markdown", "obsidian-bases", "json-canvas", "obsidian-cli", "defuddle", "knap"},
	},
	{
		URL: "https://github.com/cathrynlavery/diagram-design", Name: "Diagram Design", License: "MIT",
		Description: "生成架构图、流程图、时序图和数据模型图，输出可独立打开的 HTML + SVG，支持按品牌配色与字体定制。",
		Homepage:    "https://github.com/cathrynlavery/diagram-design",
		Skills:      []string{"diagram-design"},
	},
}

type skillSearchResult struct {
	URL      string   `json:"url"`
	Source   string   `json:"source"`
	Skills   []string `json:"skills"`
	Installs int      `json:"installs"`
}

var skillSearchSource = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)

func searchSkills(ctx context.Context, client *http.Client, endpoint, query string) ([]skillSearchResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	address, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	address.RawQuery = url.Values{"q": {query}, "limit": {"40"}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	response, err := client.Do(req)
	if err != nil {
		return nil, protocol.Reject("skills-search-failed", "连不上技能市场，检查网络后重试")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, protocol.Reject("skills-search-failed", "技能市场返回 "+strings.SplitN(response.Status, " ", 2)[0])
	}
	unrecognized := protocol.Reject("skills-search-failed", "技能市场返回的内容无法识别")
	const limit = 4 << 20
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || len(data) > limit {
		return nil, unrecognized
	}
	fields, err := object(data)
	if err != nil {
		return nil, unrecognized
	}
	var rows []json.RawMessage
	if raw := fields["skills"]; raw != nil && (string(raw) == "null" || json.Unmarshal(raw, &rows) != nil) {
		return nil, unrecognized
	}
	results := []skillSearchResult{}
	byURL := make(map[string]int)
	for _, raw := range rows {
		fields, err := object(raw)
		var row struct {
			Source   *string
			SkillID  *string
			Name     *string
			Installs int
		}
		if err != nil || json.Unmarshal(raw, &row) != nil || row.Source == nil ||
			string(fields["skillId"]) == "null" || string(fields["name"]) == "null" || string(fields["installs"]) == "null" {
			return nil, unrecognized
		}
		if !skillSearchSource.MatchString(*row.Source) {
			continue
		}
		sourceURL := normalizedSkillURL(&url.URL{Scheme: "https", Host: "github.com", Path: "/" + *row.Source})
		index, ok := byURL[sourceURL]
		if !ok {
			index = len(results)
			byURL[sourceURL] = index
			results = append(results, skillSearchResult{URL: sourceURL, Source: strings.TrimPrefix(sourceURL, "https://github.com/"), Skills: []string{}})
		}
		name := row.SkillID
		if name == nil {
			name = row.Name
		}
		if name != nil && *name != "" && !slices.Contains(results[index].Skills, *name) {
			results[index].Skills = append(results[index].Skills, *name)
		}
		results[index].Installs = max(results[index].Installs, row.Installs)
	}
	return results, nil
}

type localSkill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Dir         string `json:"dir"`
}

type localSkillFolder struct {
	Dir    string       `json:"dir"`
	Agents []string     `json:"agents"`
	Skills []localSkill `json:"skills"`
}

func (s *Server) localSkillDirs(agent string) []string {
	home := s.home
	generic := filepath.Join(home, ".agents", "skills")
	fallback := func(key, path string) string {
		if value := os.Getenv(key); value != "" {
			return value
		}
		return path
	}
	switch agent {
	case "claude", "codebuddy":
		return []string{filepath.Join(s.accountHomes().Config(agent), "skills")}
	case "codex":
		return []string{filepath.Join(s.accountHomes().Config(agent), "skills"), generic, "/etc/codex/skills"}
	case "cursor":
		dirs := []string{}
		for _, name := range []string{".cursor", ".claude", ".codex", ".grok", ".agents"} {
			dirs = append(dirs, filepath.Join(home, name, "skills"))
		}
		return dirs
	case "opencode":
		config := fallback("OPENCODE_CONFIG_DIR", filepath.Join(fallback("XDG_CONFIG_HOME", filepath.Join(home, ".config")), "opencode"))
		dirs := []string{filepath.Join(config, "skill"), filepath.Join(config, "skills")}
		if os.Getenv("OPENCODE_DISABLE_CLAUDE_CODE") == "" && os.Getenv("OPENCODE_DISABLE_CLAUDE_CODE_SKILLS") == "" {
			dirs = append(dirs, filepath.Join(home, ".claude", "skills"))
		}
		return append(dirs, generic)
	case "pi":
		return []string{filepath.Join(s.piConfigHome(), "skills"), generic}
	case "antigravity":
		return []string{filepath.Join(home, ".gemini", "config", "skills"), filepath.Join(home, ".gemini", "antigravity-cli", "skills"), filepath.Join(home, ".gemini", "skills")}
	case "zcode":
		return []string{filepath.Join(home, ".zcode", "skills"), generic}
	case "kimi":
		dirs := []string{filepath.Join(home, ".kimi", "skills"), filepath.Join(home, ".claude", "skills"), filepath.Join(home, ".codex", "skills")}
		for _, dir := range []string{filepath.Join(home, ".config", "agents", "skills"), generic} {
			if _, err := os.Stat(dir); err == nil {
				return append(dirs, dir)
			}
		}
		return dirs
	case "gemini":
		home = fallback("GEMINI_CLI_HOME", home)
		return []string{filepath.Join(home, ".gemini", "skills"), filepath.Join(home, ".agents", "skills")}
	case "codearts":
		return []string{filepath.Join(home, ".codeartsdoer", "skills")}
	}
	return nil
}

func (s *Server) localSkillFolders() []localSkillFolder {
	folders := []localSkillFolder{}
	var directories []os.FileInfo
	for _, agent := range agentKinds {
		for _, dir := range s.localSkillDirs(agent) {
			info, err := os.Stat(dir)
			if err != nil {
				continue
			}
			index := slices.IndexFunc(directories, func(known os.FileInfo) bool { return os.SameFile(known, info) })
			if index < 0 {
				directories = append(directories, info)
				folders = append(folders, localSkillFolder{Dir: dir, Agents: []string{agent}, Skills: readLocalSkills(dir)})
			} else if !slices.Contains(folders[index].Agents, agent) {
				folders[index].Agents = append(folders[index].Agents, agent)
			}
		}
	}
	return folders
}

func readLocalSkills(dir string) []localSkill {
	found := []localSkill{}
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if len(found) == 500 {
			break
		}
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		folder := filepath.Join(dir, entry.Name())
		file := filepath.Join(folder, "SKILL.md")
		if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		if (entry.Name() == imagegen.SkillName || entry.Name() == browserSkillName) && managedskill.IsManagedSkill(folder, data) {
			continue
		}
		fields := parseSkillFrontmatter(string(data))
		name := strings.TrimSpace(fields["name"])
		if name == "" {
			name = entry.Name()
		}
		description := strings.Join(strings.Fields(fields["description"]), " ")
		short := protocol.ClipText(description, 300)
		if short != description {
			description = short + "…"
		}
		found = append(found, localSkill{Name: name, Description: description, Dir: folder})
	}
	return found
}
