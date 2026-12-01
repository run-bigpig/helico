package core

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"helico/internal/fileops"
	"helico/internal/git"
	"helico/internal/privatejson"
	"helico/internal/protocol"
	"helico/internal/store"
)

var skillBundlePlugin = skillPlugin{Name: "helico-skills", Version: "1.0.0"}

type bundledSkill struct {
	Repo   string `json:"repo"`
	Commit string `json:"commit"`
	Skill  string `json:"skill"`
}

type skillBundleManifest struct {
	Version int            `json:"version"`
	Entries []bundledSkill `json:"entries"`
	BuiltAt int64          `json:"builtAt"`
}

func skillBundleKey(entries []bundledSkill) string {
	sorted := slices.Clone(entries)
	slices.SortStableFunc(sorted, func(a, b bundledSkill) int {
		return cmp.Or(cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.Skill, b.Skill))
	})
	digest := sha256.Sum256([]byte(skillBundlePlugin.Name + "\n" + string(encodeJSON(sorted))))
	return hex.EncodeToString(digest[:8])
}

func readSkillBundleManifest(dir string) (skillBundleManifest, bool) {
	var manifest skillBundleManifest
	data, err := os.ReadFile(filepath.Join(dir, "bundle.json"))
	if err != nil || json.Unmarshal(data, &manifest) != nil || manifest.Version != 1 || manifest.Entries == nil {
		return manifest, false
	}
	valid := !slices.ContainsFunc(manifest.Entries, func(entry bundledSkill) bool {
		return !agentProfileSkillSlug.MatchString(entry.Repo) || !agentProfileSkillSlug.MatchString(entry.Skill) || !skillCommitSHA.MatchString(entry.Commit)
	})
	return manifest, valid
}

func (library *skillsLibrary) bundle(ctx context.Context, agent string, refs []skillRef) (string, error) {
	if !supportsManagedSkills(agent) {
		return "", nil
	}
	library.mu.Lock()
	defer library.mu.Unlock()
	if refs == nil {
		fallback := library.legacySkills()
		counts := make(map[string]int)
		for _, repo := range library.list() {
			if repo.appliesTo(agent) {
				for _, name := range repo.activeNames(fallback) {
					refs = append(refs, skillRef{Repo: repo.ID, Skill: name})
					counts[name]++
				}
			}
		}
		refs = slices.DeleteFunc(refs, func(ref skillRef) bool { return counts[ref.Skill] > 1 })
	}
	var entries []bundledSkill
	dirs := make(map[bundledSkill]string)
	seenNames := make(map[string]bool)
	for _, ref := range refs {
		index, err := library.require(ref.Repo)
		if err != nil {
			continue
		}
		repo := library.list()[index]
		for _, skill := range repo.Skills {
			if skill.Name != ref.Skill || skill.Problem != nil {
				continue
			}
			if seenNames[ref.Skill] {
				return "", protocol.Reject("skills-name-conflict", "两个仓库都有技能 "+ref.Skill)
			}
			seenNames[ref.Skill] = true
			entry := bundledSkill{Repo: ref.Repo, Commit: repo.Commit, Skill: ref.Skill}
			entries = append(entries, entry)
			dirs[entry] = skill.Dir
			break
		}
	}
	if len(entries) == 0 {
		return "", nil
	}
	key := skillBundleKey(entries)
	root := filepath.Join(library.root, "bundles")
	dest := filepath.Join(root, key)
	if manifest, ok := readSkillBundleManifest(dest); ok && skillBundleKey(manifest.Entries) == key {
		return dest, nil
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	temp, err := os.MkdirTemp(root, ".tmp-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(temp)
	budget := 32 << 20
	sources := make(map[string]skillCommit)
	for _, entry := range entries {
		source, ok := sources[entry.Repo]
		if !ok {
			source, err = readSkillCommit(ctx, library.repoDir(entry.Repo), entry.Commit)
			if err != nil {
				return "", err
			}
			sources[entry.Repo] = source
		}
		if err := source.copySkill(temp, dirs[entry], entry.Skill, &budget); err != nil {
			return "", err
		}
	}
	metadata := filepath.Join(temp, ".claude-plugin")
	if err := os.Mkdir(metadata, 0700); err != nil {
		return "", err
	}
	if err := privatejson.Write(filepath.Join(metadata, "plugin.json"), skillBundlePlugin); err != nil {
		return "", err
	}
	if err := privatejson.Write(filepath.Join(temp, "bundle.json"), skillBundleManifest{Version: 1, Entries: entries, BuiltAt: time.Now().UnixMilli()}); err != nil {
		return "", err
	}
	if err := fileops.Rename(ctx, temp, dest); err != nil {
		return "", err
	}
	return dest, nil
}

func (source skillCommit) copySkill(temp, dir, name string, budget *int) error {
	prefix := ""
	if dir != "." {
		prefix = dir + "/"
	}
	if source.blobs[prefix+"SKILL.md"].oid == "" {
		return errors.New("pinned skill is missing SKILL.md")
	}
	for file, blob := range source.blobs {
		relative, inside := strings.CutPrefix(file, prefix)
		if !inside || slices.Contains(strings.Split(relative, "/"), ".git") || strings.Contains(relative, "\\") {
			continue
		}
		local, err := filepath.Localize(relative)
		if err != nil {
			return err
		}
		data, err := git.ReadOutput(source.ctx, source.dir, *budget/2, "cat-file", "blob", blob.oid)
		if errors.Is(err, git.ErrOutputLimit) {
			return protocol.Reject("skills-too-large", "技能文件过大")
		}
		if err != nil {
			return err
		}
		*budget -= len(data) * 2
		mode := os.FileMode(0600)
		if blob.executable {
			mode = 0700
		}
		for _, root := range []string{"skills", filepath.Join(".agents", "skills")} {
			dest := filepath.Join(temp, root, name, local)
			if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
				return err
			}
			if err := os.WriteFile(dest, []byte(data), mode); err != nil {
				return err
			}
		}
	}
	return nil
}

func (library *skillsLibrary) removeBundlesOf(repo string) {
	root := filepath.Join(library.root, "bundles")
	dirs, _ := os.ReadDir(root)
	for _, entry := range dirs {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		manifest, valid := readSkillBundleManifest(dir)
		if valid && slices.ContainsFunc(manifest.Entries, func(skill bundledSkill) bool { return skill.Repo == repo }) {
			if err := os.RemoveAll(dir); err != nil {
				log.Printf("Remove skill bundle %s: %v", entry.Name(), err)
			}
		}
	}
}

func (s *Server) stageSkillBundle(ctx context.Context, launch store.ChatLaunch) string {
	if s.skills == nil || !supportsManagedSkills(launch.Agent) ||
		launch.ChannelInstructions != "" || len(launch.Channel) != 0 && string(launch.Channel) != "null" {
		return ""
	}
	var selection struct {
		Skills []skillRef `json:"skills"`
	}
	if len(launch.Profile) != 0 {
		if err := json.Unmarshal(launch.Profile, &selection); err != nil {
			log.Printf("Read skill selection for %s: %v", launch.ConversationID, err)
			return ""
		}
	}
	dir, err := s.skills.bundle(ctx, launch.Agent, selection.Skills)
	if err != nil {
		log.Printf("Prepare skill bundle for %s: %v", launch.ConversationID, err)
	}
	return dir
}

func agentSkillDirectory(bundle string) string {
	return filepath.Join(bundle, ".agents", "skills")
}
