package codearts

import (
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

type skill struct {
	name, display, description, path string
}

func skillDirectories(cwd string, environment map[string]string) ([]string, map[string]string) {
	const key = "OPENCODE_CONFIG_CONTENT"
	raw, exists := environment[key]
	if !exists {
		raw = os.Getenv(key)
	}
	var config map[string]json.RawMessage
	_ = json.Unmarshal([]byte(raw), &config)
	var content map[string]json.RawMessage
	_ = json.Unmarshal(config["skills"], &content)
	var paths []string
	_ = json.Unmarshal(content["paths"], &paths)
	directories := []string{filepath.Join(cwd, ".codeartsdoer", "skills")}
	home, exists := environment["HOME"]
	if !exists || home == "" {
		home, _ = os.UserHomeDir()
	}
	if home != "" {
		directories = append(directories, filepath.Join(home, ".codeartsdoer", "skills"))
	}
	for _, dir := range paths {
		if dir != "" && !slices.Contains(directories, dir) {
			directories = append(directories, dir)
		}
	}
	if content["paths"] == nil {
		return directories, environment
	}
	content["paths"], _ = json.Marshal(directories)
	config["skills"], _ = json.Marshal(content)
	encoded, err := json.Marshal(config)
	if err != nil {
		return directories, environment
	}
	extra := make(map[string]string, len(environment)+1)
	maps.Copy(extra, environment)
	extra[key] = string(encoded)
	return directories, extra
}

var skillFrontMatter = regexp.MustCompile(`(?s)^---\r?\n(.*?)\r?\n---(?:\r?\n|$)`)

func readSkills(directories []string, commands []vendorCommand) []skill {
	var skills []skill
	seen := make(map[string]bool)
	for _, command := range commands {
		seen[command.Name] = true
	}
	for _, dir := range directories {
		folders, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, folder := range folders {
			if strings.HasPrefix(folder.Name(), ".") {
				continue
			}
			path := filepath.Join(dir, folder.Name(), "SKILL.md")
			info, err := os.Stat(path)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			file, err := os.Open(path)
			if err != nil {
				continue
			}
			head, err := io.ReadAll(io.LimitReader(file, 64*1024))
			_ = file.Close()
			if err != nil {
				continue
			}
			var metadata struct{ Name, Description string }
			if matches := skillFrontMatter.FindSubmatch(head); len(matches) > 1 {
				_ = yaml.Unmarshal(matches[1], &metadata)
			}
			display := strings.TrimSpace(metadata.Name)
			if display == "" {
				display = folder.Name()
			}
			name := strings.Join(strings.Fields(display), "-")
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			skills = append(skills, skill{name: name, display: display,
				description: strings.Join(strings.Fields(metadata.Description), " "), path: path})
		}
	}
	return skills
}
