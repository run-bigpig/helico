package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"helico/internal/fileops"
	"helico/internal/git"
	"helico/internal/privatejson"
	"helico/internal/protocol"
)

var skillCommitSHA = regexp.MustCompile(`^[a-f0-9]{40}$`)

type managedSkillAgent struct{ kind, label string }

var managedSkillAgents = []managedSkillAgent{
	{"claude", "Claude Code"}, {"cursor", "Cursor"}, {"opencode", "OpenCode"},
	{"pi", "Pi"}, {"dsh", "DeepSeek Harness"}, {"codearts", "CodeArts"},
}

type skillRef struct {
	Repo  string `json:"repo"`
	Skill string `json:"skill"`
}

type skillActivation struct {
	Mode   string   `json:"mode"`
	Skills []string `json:"skills"`
	Agents []string `json:"agents"`
}

func (activation skillActivation) valid() bool {
	return (activation.Mode == "all" || activation.Mode == "selected") &&
		activation.Skills != nil && len(activation.Skills) <= 10000 && len(activation.Agents) <= 100 &&
		!slices.ContainsFunc(activation.Skills, func(name string) bool { return !agentProfileSkillSlug.MatchString(name) }) &&
		!slices.ContainsFunc(activation.Agents, func(agent string) bool { return !slices.Contains(agentKinds, agent) })
}

func supportsManagedSkills(agent string) bool {
	return slices.ContainsFunc(managedSkillAgents, func(entry managedSkillAgent) bool { return entry.kind == agent })
}

type skillRepo struct {
	ID                 string           `json:"id"`
	URL                string           `json:"url"`
	Commit             string           `json:"commit"`
	PreviousCommit     *string          `json:"previousCommit"`
	InstalledAt        int64            `json:"installedAt"`
	UpdatedAt          int64            `json:"updatedAt"`
	Plugin             *skillPlugin     `json:"plugin"`
	Skills             []skillEntry     `json:"skills"`
	Activation         *skillActivation `json:"activation,omitempty"`
	PreviousActivation json.RawMessage  `json:"previousActivation,omitempty"`
}

type skillLock struct {
	Version int         `json:"version"`
	Repos   []skillRepo `json:"repos"`
}

type skillsLibrary struct {
	mu           sync.Mutex
	root         string
	repos        atomic.Pointer[[]skillRepo]
	changed      func([]skillRepo)
	legacySkills func() []skillRef
}

func (library *skillsLibrary) repoDir(id string) string {
	return filepath.Join(library.root, "repos", id)
}

func (library *skillsLibrary) load(ctx context.Context) error {
	data, err := os.ReadFile(filepath.Join(library.root, "skills.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var lock skillLock
	if err := json.Unmarshal(data, &lock); err != nil {
		return err
	}
	if lock.Version != 1 || lock.Repos == nil {
		return errors.New("invalid skills lock version or repository list")
	}
	known := make(map[string]bool)
	for _, repo := range lock.Repos {
		var previous *skillActivation
		if !agentProfileSkillSlug.MatchString(repo.ID) || known[repo.ID] || !skillCommitSHA.MatchString(repo.Commit) ||
			repo.PreviousCommit != nil && !skillCommitSHA.MatchString(*repo.PreviousCommit) ||
			repo.Skills == nil || repo.Activation != nil && !repo.Activation.valid() ||
			len(repo.PreviousActivation) != 0 && (json.Unmarshal(repo.PreviousActivation, &previous) != nil || previous != nil && !previous.valid()) ||
			slices.ContainsFunc(repo.Skills, func(entry skillEntry) bool {
				return !agentProfileSkillSlug.MatchString(entry.Name) || !fs.ValidPath(entry.Dir) || strings.Contains(entry.Dir, "\\")
			}) {
			return fmt.Errorf("invalid skill repository %q in lock", repo.ID)
		}
		known[repo.ID] = true
	}
	library.repos.Store(&lock.Repos)
	for _, repo := range lock.Repos {
		dir := library.repoDir(repo.ID)
		if !fileops.IsDirectory(filepath.Join(dir, ".git")) {
			log.Printf("Restore skill pin %s: checkout missing", repo.ID)
			continue
		}
		if git.Read(ctx, dir, "rev-parse", "HEAD") != repo.Commit {
			if err := writeGitAction(ctx, dir, "checkout", "--detach", "--force", "--quiet", repo.Commit); err != nil {
				log.Printf("Restore skill pin %s: %v", repo.ID, err)
			}
		}
	}
	return nil
}

func (library *skillsLibrary) list() []skillRepo {
	if repos := library.repos.Load(); repos != nil {
		return *repos
	}
	return []skillRepo{}
}

func (library *skillsLibrary) save(repos []skillRepo) error {
	if err := privatejson.Write(filepath.Join(library.root, "skills.json"), skillLock{Version: 1, Repos: repos}); err != nil {
		return err
	}
	library.repos.Store(&repos)
	library.changed(repos)
	return nil
}

func (library *skillsLibrary) require(id string) (int, error) {
	index := slices.IndexFunc(library.list(), func(repo skillRepo) bool { return repo.ID == id })
	if index < 0 {
		return 0, protocol.Reject("skills-unknown", "没有这个技能仓库")
	}
	return index, nil
}

func normalizedSkillURL(address *url.URL) string {
	parts := strings.FieldsFunc(strings.TrimRight(address.EscapedPath(), "/"), func(ch rune) bool { return ch == '/' })
	if address.Scheme == "https" && strings.EqualFold(address.Hostname(), "github.com") &&
		(address.Port() == "" || address.Port() == "443") && address.User == nil &&
		address.RawQuery == "" && !address.ForceQuery && address.Fragment == "" && len(parts) == 2 {
		repo := strings.ToLower(strings.Join(parts, "/"))
		return "https://github.com/" + strings.TrimSuffix(repo, ".git")
	}
	copy := *address
	copy.Host = strings.ToLower(copy.Host)
	if copy.Scheme == "https" && copy.Path == "" {
		copy.Path = "/"
	}
	return copy.String()
}

func skillInstallURL(raw string) (string, error) {
	address, err := url.Parse(raw)
	if err != nil || !address.IsAbs() || address.Scheme == "https" && address.Hostname() == "" {
		return "", protocol.Reject("skills-invalid-url", "不是有效的地址")
	}
	if address.Scheme != "https" || strings.IndexFunc(raw, unicode.IsSpace) >= 0 {
		return "", protocol.Reject("skills-invalid-url", "只接受 https:// 地址")
	}
	return normalizedSkillURL(address), nil
}

func skillRepoID(address string) string {
	parsed, _ := url.Parse(address)
	parts := strings.FieldsFunc(parsed.EscapedPath(), func(ch rune) bool { return ch == '/' })
	base := strings.ToLower(strings.Join(parts[max(0, len(parts)-2):], "-"))
	base = skillDashes.ReplaceAllString(skillSlug.ReplaceAllString(strings.TrimSuffix(base, ".git"), "-"), "-")
	return protocolSkillSlug(base, "skills")
}

func (library *skillsLibrary) install(ctx context.Context, rawURL string) (skillRepo, error) {
	address, err := skillInstallURL(rawURL)
	if err != nil {
		return skillRepo{}, err
	}
	repos := library.list()
	for _, repo := range repos {
		existing, err := url.Parse(repo.URL)
		if err == nil && normalizedSkillURL(existing) == address {
			return skillRepo{}, protocol.Reject("skills-already-installed", "这个仓库已经安装")
		}
	}
	base := skillRepoID(address)
	id := base
	for n := 2; slices.ContainsFunc(repos, func(repo skillRepo) bool { return repo.ID == id }); n++ {
		suffix := "-" + strconv.Itoa(n)
		id = base[:min(64-len(suffix), len(base))] + suffix
	}
	parent := filepath.Dir(library.repoDir(id))
	if err := os.MkdirAll(parent, 0700); err != nil {
		return skillRepo{}, err
	}
	temp, err := os.MkdirTemp(parent, ".tmp-")
	if err != nil {
		return skillRepo{}, err
	}
	defer os.RemoveAll(temp)
	if err := writeGitAction(ctx, parent, "clone", "--quiet", "--no-tags", "--no-recurse-submodules", "--", address, temp); err != nil {
		return skillRepo{}, err
	}
	commit, err := writeRepositoryGit(ctx, temp, "git-operation-failed", "rev-parse", "HEAD")
	if err != nil {
		return skillRepo{}, err
	}
	if !skillCommitSHA.MatchString(commit) {
		return skillRepo{}, protocol.Reject("skills-bad-commit", "仓库里没有这个提交，请重新检查更新")
	}
	if err := writeGitAction(ctx, temp, "checkout", "--detach", "--quiet", commit); err != nil {
		return skillRepo{}, err
	}
	source, skills, err := usableSkillCommit(ctx, temp, commit)
	if err != nil {
		return skillRepo{}, err
	}
	plugin := source.plugin()
	dir := library.repoDir(id)
	if err := os.RemoveAll(dir); err != nil {
		return skillRepo{}, err
	}
	if err := fileops.Rename(ctx, temp, dir); err != nil {
		return skillRepo{}, err
	}
	now := time.Now().UnixMilli()
	repo := skillRepo{ID: id, URL: address, Commit: commit, InstalledAt: now, UpdatedAt: now,
		Plugin: plugin, Skills: skills, Activation: &skillActivation{Mode: "selected", Skills: []string{}}}
	if err := library.save(append(slices.Clone(repos), repo)); err != nil {
		return skillRepo{}, errors.Join(err, os.RemoveAll(dir))
	}
	return repo, nil
}

func usableSkillCommit(ctx context.Context, dir, commit string) (skillCommit, []skillEntry, error) {
	source, err := readSkillCommit(ctx, dir, commit)
	if err != nil {
		return source, nil, err
	}
	skills, err := source.catalog()
	if err != nil {
		return source, nil, err
	}
	var problems []string
	for _, skill := range skills {
		if skill.Problem == nil {
			return source, skills, nil
		}
		if len(problems) < 3 {
			problems = append(problems, skill.Dir+"："+*skill.Problem)
		}
	}
	message := "仓库里没有找到 SKILL.md（已扫描技能目录、根目录和各级子目录）"
	if len(problems) > 0 {
		message = "仓库里没有可用的技能（" + strings.Join(problems, "；") + "）"
	}
	return source, nil, protocol.Reject("skills-none-found", message)
}

func (repo skillRepo) activeNames(fallback []skillRef) []string {
	var names []string
	for _, entry := range repo.Skills {
		if entry.Problem != nil {
			continue
		}
		if repo.Activation != nil {
			if repo.Activation.Mode == "all" || slices.Contains(repo.Activation.Skills, entry.Name) {
				names = append(names, entry.Name)
			}
		} else if slices.Contains(fallback, skillRef{Repo: repo.ID, Skill: entry.Name}) {
			names = append(names, entry.Name)
		}
	}
	return names
}

func (repo skillRepo) appliesTo(agent string) bool {
	return repo.Activation == nil || repo.Activation.Agents == nil || slices.Contains(repo.Activation.Agents, agent)
}

func (library *skillsLibrary) requireNoConflicts(repos []skillRepo, id string) error {
	var conflicts []string
	fallback := library.legacySkills()
	for _, agent := range managedSkillAgents {
		byName := make(map[string][]string)
		var order []string
		for _, repo := range repos {
			if !repo.appliesTo(agent.kind) {
				continue
			}
			for _, name := range repo.activeNames(fallback) {
				if byName[name] == nil {
					order = append(order, name)
				}
				byName[name] = append(byName[name], repo.ID)
			}
		}
		for _, name := range order {
			ids := byName[name]
			if len(ids) > 1 && slices.Contains(ids, id) {
				conflicts = append(conflicts, name+" · "+agent.label+"："+strings.Join(ids, "、"))
			}
		}
	}
	if len(conflicts) > 0 {
		return protocol.Reject("skills-name-conflict", strings.Join(conflicts[:min(len(conflicts), 5)], "；"))
	}
	return nil
}

func uniqueSkillSelection(values []string) []string {
	if values == nil {
		return nil
	}
	unique := make([]string, 0, len(values))
	seen := make(map[string]bool)
	for _, value := range values {
		if !seen[value] {
			unique = append(unique, value)
			seen[value] = true
		}
	}
	return unique
}

func (library *skillsLibrary) setActivation(index int, activation skillActivation) (skillRepo, error) {
	repo := library.list()[index]
	for _, name := range activation.Skills {
		if !slices.ContainsFunc(repo.Skills, func(entry skillEntry) bool { return entry.Name == name && entry.Problem == nil }) {
			return skillRepo{}, protocol.Reject("skills-invalid-selection", "所选技能已不存在或不可用，请重新选择")
		}
	}
	if slices.ContainsFunc(activation.Agents, func(agent string) bool { return !supportsManagedSkills(agent) }) {
		return skillRepo{}, protocol.Reject("skills-invalid-selection", "所选 Agent 暂不支持技能")
	}
	activation.Skills = uniqueSkillSelection(activation.Skills)
	activation.Agents = uniqueSkillSelection(activation.Agents)
	repo.Activation = &activation
	repos := slices.Clone(library.list())
	repos[index] = repo
	if err := library.requireNoConflicts(repos, repo.ID); err != nil {
		return skillRepo{}, err
	}
	return repo, library.save(repos)
}

type skillChange struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type skillUpdateCheck struct {
	ID      string        `json:"id"`
	Current string        `json:"current"`
	Latest  string        `json:"latest"`
	Behind  int           `json:"behind"`
	Skills  []skillEntry  `json:"skills"`
	Changes []skillChange `json:"changes"`
}

func (library *skillsLibrary) checkUpdate(ctx context.Context, repo skillRepo) (skillUpdateCheck, error) {
	dir := library.repoDir(repo.ID)
	if !fileops.IsDirectory(filepath.Join(dir, ".git")) {
		return skillUpdateCheck{}, protocol.Reject("git-operation-failed", "技能仓库目录不存在")
	}
	if err := writeGitAction(ctx, dir, "fetch", "--quiet", "--no-tags", "origin", "HEAD"); err != nil {
		return skillUpdateCheck{}, err
	}
	latest, err := writeRepositoryGit(ctx, dir, "git-operation-failed", "rev-parse", "FETCH_HEAD")
	if err != nil {
		return skillUpdateCheck{}, err
	}
	count, err := writeRepositoryGit(ctx, dir, "git-operation-failed", "rev-list", "--count", repo.Commit+".."+latest)
	if err != nil {
		return skillUpdateCheck{}, err
	}
	behind, err := strconv.Atoi(count)
	if err != nil {
		return skillUpdateCheck{}, err
	}
	source, err := readSkillCommit(ctx, dir, latest)
	if err != nil {
		return skillUpdateCheck{}, err
	}
	skills, err := source.catalog()
	if err != nil {
		return skillUpdateCheck{}, err
	}
	files, err := git.ReadOutput(ctx, dir, 16<<20, "diff", "--name-only", "-z", repo.Commit, latest, "--")
	if err != nil {
		return skillUpdateCheck{}, err
	}
	return skillUpdateCheck{ID: repo.ID, Current: repo.Commit, Latest: latest, Behind: behind, Skills: skills,
		Changes: skillUpdateChanges(repo.Skills, skills, strings.Split(strings.TrimSuffix(files, "\x00"), "\x00"))}, nil
}

func skillUpdateChanges(before, after []skillEntry, files []string) []skillChange {
	changes := []skillChange{}
	for _, skill := range after {
		index := slices.IndexFunc(before, func(entry skillEntry) bool { return entry.Name == skill.Name })
		if index < 0 {
			changes = append(changes, skillChange{Name: skill.Name, Kind: "added"})
			continue
		}
		previous := before[index]
		if previous.Dir != skill.Dir || previous.Description != skill.Description || !equalAgent(previous.Problem, skill.Problem) ||
			slices.ContainsFunc(files, func(file string) bool {
				return file != "" && (skill.Dir == "." || strings.HasPrefix(file, skill.Dir+"/"))
			}) {
			changes = append(changes, skillChange{Name: skill.Name, Kind: "changed"})
		}
	}
	for _, skill := range before {
		if !slices.ContainsFunc(after, func(entry skillEntry) bool { return entry.Name == skill.Name }) {
			changes = append(changes, skillChange{Name: skill.Name, Kind: "removed"})
		}
	}
	slices.SortStableFunc(changes, func(a, b skillChange) int { return cmp.Compare(a.Name, b.Name) })
	return changes
}

func (library *skillsLibrary) move(ctx context.Context, index int, commit string, rollback, allowUnavailable bool) (skillRepo, error) {
	repo := library.list()[index]
	dir := library.repoDir(repo.ID)
	if rollback {
		if repo.PreviousCommit == nil {
			return skillRepo{}, protocol.Reject("skills-nothing-to-rollback", "没有可回退的版本")
		}
		commit = *repo.PreviousCommit
	}
	if !fileops.IsDirectory(filepath.Join(dir, ".git")) || writeGitAction(ctx, dir, "cat-file", "-e", commit+"^{commit}") != nil {
		return skillRepo{}, protocol.Reject("skills-bad-commit", "仓库里没有这个提交，请重新检查更新")
	}
	source, skills, err := usableSkillCommit(ctx, dir, commit)
	if err != nil {
		return skillRepo{}, err
	}
	available := make(map[string]bool)
	for _, skill := range skills {
		available[skill.Name] = skill.Problem == nil
	}
	if !rollback && !allowUnavailable {
		names := repo.activeNames(library.legacySkills())
		unavailable := slices.DeleteFunc(names, func(name string) bool { return available[name] })
		if len(unavailable) > 0 {
			return skillRepo{}, protocol.Reject("skills-update-confirmation", strings.Join(unavailable, "、"))
		}
	}
	activation := repo.Activation
	if rollback && repo.PreviousActivation != nil {
		activation = nil
		_ = json.Unmarshal(repo.PreviousActivation, &activation)
	}
	if activation != nil {
		copy := *activation
		copy.Skills = slices.DeleteFunc(slices.Clone(copy.Skills), func(name string) bool { return !available[name] })
		activation = &copy
	}
	moved := repo
	moved.Commit, moved.PreviousCommit = commit, &repo.Commit
	moved.Activation, moved.PreviousActivation = activation, encodeJSON(repo.Activation)
	moved.Plugin, moved.Skills, moved.UpdatedAt = source.plugin(), skills, time.Now().UnixMilli()
	repos := slices.Clone(library.list())
	repos[index] = moved
	if err := library.requireNoConflicts(repos, repo.ID); err != nil {
		return skillRepo{}, err
	}
	err = writeGitAction(ctx, dir, "checkout", "--detach", "--force", "--quiet", commit)
	if err == nil {
		err = library.save(repos)
	}
	if err != nil {
		return skillRepo{}, errors.Join(err, writeGitAction(context.WithoutCancel(ctx), dir, "checkout", "--detach", "--force", "--quiet", repo.Commit))
	}
	return moved, nil
}

func (library *skillsLibrary) remove(index int) error {
	repos := slices.Clone(library.list())
	id := repos[index].ID
	if err := library.save(slices.Delete(repos, index, index+1)); err != nil {
		return err
	}
	if err := os.RemoveAll(library.repoDir(id)); err != nil {
		log.Printf("Remove skill checkout %s: %v", id, err)
	}
	library.removeBundlesOf(id)
	return nil
}
