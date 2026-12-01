package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"helico/internal/fileops"
	"helico/internal/git"
)

type skillEntry struct {
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Dir         string  `json:"dir"`
	Problem     *string `json:"problem"`
}

type skillPlugin struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

var (
	skillScalar = regexp.MustCompile(`^([A-Za-z0-9_-]+):(?:\s+(.*))?$`)
	skillBlock  = regexp.MustCompile(`^([|>])[+-]?$`)
	skillSlug   = regexp.MustCompile(`[^a-z0-9-]+`)
	skillDashes = regexp.MustCompile(`-+`)
)

func parseSkillFrontmatter(text string) map[string]string {
	lines := strings.Split(strings.ReplaceAll(strings.TrimPrefix(text, "\ufeff"), "\r\n", "\n"), "\n")
	if strings.TrimSpace(lines[0]) != "---" {
		return nil
	}
	end := slices.IndexFunc(lines[1:], func(line string) bool { return strings.TrimSpace(line) == "---" })
	if end < 0 {
		return nil
	}
	lines = lines[1 : end+1]
	fields := make(map[string]string)
	for i := 0; i < len(lines); i++ {
		match := skillScalar.FindStringSubmatch(lines[i])
		if match == nil {
			continue
		}
		key, value := match[1], strings.TrimSpace(match[2])
		if block := skillBlock.FindStringSubmatch(value); block != nil {
			var kept []string
			for i+1 < len(lines) && (lines[i+1] == "" || strings.IndexFunc(lines[i+1], unicode.IsSpace) == 0) {
				i++
				kept = append(kept, strings.TrimSpace(lines[i]))
			}
			separator := " "
			if block[1] == "|" {
				separator = "\n"
			}
			value = strings.TrimSpace(strings.Join(kept, separator))
		} else if len(value) > 0 && (value[0] == '"' || value[0] == '\'') && value[0] == value[len(value)-1] {
			value = strings.TrimPrefix(strings.TrimSuffix(value, value[:1]), value[:1])
		}
		fields[key] = value
	}
	return fields
}

func skillEntryFromText(dir, text string) skillEntry {
	fields := parseSkillFrontmatter(text)
	name, named := fields["name"]
	folder := path.Base(dir)
	if dir != "." && !named {
		name = folder
	}
	slug := folder
	if dir == "." {
		slug = name
	}
	if !agentProfileSkillSlug.MatchString(slug) {
		slug = protocolSkillSlug(slug, "skill")
	}
	entry := skillEntry{Name: slug, Dir: dir, Description: fields["description"]}
	var problem string
	switch {
	case fields == nil:
		problem = "SKILL.md 没有 frontmatter"
	case dir == "." && name == "":
		problem = "缺少 name"
	case dir == "." && !agentProfileSkillSlug.MatchString(name):
		problem = "name 只能用小写字母、数字和连字符"
	case dir != "." && !agentProfileSkillSlug.MatchString(folder):
		problem = "目录名只能用小写字母、数字和连字符"
	case dir != "." && name != folder:
		problem = "name 是 " + name + "，与目录名不一致"
	case entry.Description == "":
		problem = "缺少 description"
	case textLength(entry.Description) > 1024:
		problem = "description 超过 1024 字符"
	}
	entry.Problem = optionalText(problem)
	return entry
}

func protocolSkillSlug(value, fallback string) string {
	value = strings.Trim(skillSlug.ReplaceAllString(strings.ToLower(value), "-"), "-")
	if value == "" {
		return fallback
	}
	return value[:min(len(value), 64)]
}

// Read metadata from a commit so a preview cannot move the checkout or follow a symlink.
type skillCommit struct {
	ctx     context.Context
	dir     string
	folders map[string][]string
	blobs   map[string]skillBlob
}

type skillBlob struct {
	oid        string
	executable bool
}

func readSkillCommit(ctx context.Context, dir, commit string) (skillCommit, error) {
	source := skillCommit{ctx: ctx, dir: dir, folders: make(map[string][]string), blobs: make(map[string]skillBlob)}
	if !fileops.IsDirectory(filepath.Join(dir, ".git")) {
		return source, errors.New("skill repository checkout is missing")
	}
	listing, err := git.ReadOutput(ctx, dir, 16<<20, "ls-tree", "-r", "-t", "-z", commit)
	if err != nil {
		return source, err
	}
	for entry := range strings.SplitSeq(listing, "\x00") {
		header, filename, _ := strings.Cut(entry, "\t")
		fields := strings.Fields(header)
		if len(fields) != 3 {
			continue
		}
		if fields[1] == "tree" {
			parent, folder := path.Dir(filename), path.Base(filename)
			source.folders[parent] = append(source.folders[parent], folder)
		}
		if fields[0] == "100644" || fields[0] == "100755" {
			source.blobs[filename] = skillBlob{oid: fields[2], executable: fields[0] == "100755"}
		}
	}
	return source, nil
}

func (source skillCommit) read(file string) (string, error) {
	return git.ReadOutput(source.ctx, source.dir, 16<<20, "cat-file", "blob", source.blobs[file].oid)
}

func (source skillCommit) catalog() ([]skillEntry, error) {
	entries := []skillEntry{}
	var scan func(string) error
	scan = func(parent string) error {
		folders := source.folders[parent]
		slices.Sort(folders)
		for _, folder := range folders {
			if strings.HasPrefix(folder, ".") || folder == "node_modules" || folder == "vendor" {
				continue
			}
			dir := path.Join(parent, folder)
			if file := dir + "/SKILL.md"; source.blobs[file].oid != "" {
				text, err := source.read(file)
				if err != nil {
					return err
				}
				entries = append(entries, skillEntryFromText(dir, text))
			} else if err := scan(dir); err != nil {
				return err
			}
		}
		return nil
	}
	for _, root := range []string{"skills", ".agents/skills", ".claude/skills", ".codex/skills"} {
		if err := scan(root); err != nil {
			return nil, err
		}
		if len(entries) != 0 {
			break
		}
	}
	if len(entries) == 0 {
		if source.blobs["SKILL.md"].oid != "" {
			text, err := source.read("SKILL.md")
			if err != nil {
				return nil, err
			}
			return []skillEntry{skillEntryFromText(".", text)}, nil
		}
		if err := scan("."); err != nil {
			return nil, err
		}
	}
	paths := make(map[string][]string)
	for _, entry := range entries {
		if entry.Problem == nil {
			paths[entry.Name] = append(paths[entry.Name], entry.Dir)
		}
	}
	for i, entry := range entries {
		if entry.Problem == nil && len(paths[entry.Name]) > 1 {
			entries[i].Problem = optionalText("技能名重复：" + strings.Join(paths[entry.Name], "、"))
		}
	}
	slices.SortFunc(entries, func(a, b skillEntry) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Dir, b.Dir)) })
	return entries, nil
}

func (source skillCommit) plugin() *skillPlugin {
	const file = ".claude-plugin/plugin.json"
	if source.blobs[file].oid == "" {
		return nil
	}
	text, err := source.read(file)
	var fields map[string]json.RawMessage
	var manifest skillPlugin
	if err != nil || json.Unmarshal([]byte(text), &fields) != nil ||
		json.Unmarshal(fields["name"], &manifest.Name) != nil || manifest.Name == "" {
		return nil
	}
	_ = json.Unmarshal(fields["version"], &manifest.Version)
	return &manifest
}
