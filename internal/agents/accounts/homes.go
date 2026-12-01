package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"helico/internal/fileops"
	"helico/internal/privatejson"
)

// Homes identifies the data and user directories used by Agent accounts.
type Homes struct {
	UserHome string
	DataHome string
}

func writeAccountFile(path string, content []byte) error {
	if saved, err := os.ReadFile(path); err == nil && string(saved) == string(content) {
		return nil
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".account-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(content)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return fileops.Rename(context.Background(), file.Name(), path)
}

// Config returns the default configuration directory, including environment overrides.
func (homes Homes) Config(agent string) string {
	variable, folder := configLocation(agent)
	if path := os.Getenv(variable); path != "" {
		return path
	}
	return filepath.Join(homes.UserHome, folder)
}

func configLocation(agent string) (variable, folder string) {
	switch agent {
	case "codex":
		return "CODEX_HOME", ".codex"
	case "claude":
		return "CLAUDE_CONFIG_DIR", ".claude"
	case "codebuddy":
		return "CODEBUDDY_CONFIG_DIR", ".codebuddy"
	}
	return "", ""
}

// Environment returns the CLI environment override for an isolated account.
func Environment(agent, home string) map[string]string {
	variable, _ := configLocation(agent)
	if home == "" || variable == "" {
		return nil
	}
	return map[string]string{variable: home}
}

// Path returns the isolated configuration directory for an account.
func (homes Homes) Path(agent, id string) string {
	if id == "default" {
		return ""
	}
	return filepath.Join(homes.DataHome, "agent-accounts", agent, id)
}

// Check verifies that the account path and its parents are directories without redirection.
func (homes Homes) Check(home string, create bool) error {
	root := filepath.Join(homes.DataHome, "agent-accounts")
	parent := filepath.Dir(home)
	paths := []string{root, parent, home}
	if parent == root {
		paths = []string{root, home}
	}
	for _, dir := range paths {
		info, err := os.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			if !create {
				return nil
			}
			if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			info, err = os.Lstat(dir)
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("invalid agent account directory %q", dir)
		}
	}
	return nil
}

// Prepare populates the isolated directory with shared settings and history.
func (homes Homes) Prepare(agent, home string) error {
	if err := homes.Check(home, true); err != nil {
		return err
	}
	own, err := filepath.Abs(homes.Config(agent))
	if err != nil {
		return err
	}
	if fileops.SameDirectory(own, home) {
		return fmt.Errorf("agent account directory is the default configuration directory")
	}
	var dirs, files, existing []string
	switch agent {
	case "codex":
		dirs = []string{"sessions", "archived_sessions"}
		files = []string{"history.jsonl"}
		entries, err := os.ReadDir(own)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			switch {
			case name == "auth.json", name == "sessions", name == "archived_sessions", name == "history.jsonl",
				strings.HasSuffix(name, ".lock"), strings.HasSuffix(name, "-wal"), strings.HasSuffix(name, "-shm"), strings.HasSuffix(name, "-journal"):
			default:
				existing = append(existing, name)
			}
		}
	case "claude":
		dirs = []string{"projects", "file-history", "todos", "plans", "shell-snapshots", "session-env", "paste-cache", "tasks", "transcripts"}
		files = []string{"history.jsonl"}
		existing = []string{"skills", "plugins", "agents", "commands", "output-styles"}
	case "codebuddy":
		dirs = []string{"projects"}
		existing = []string{"skills", "agents", "commands", "plugins", ".mcp.json", "models.json"}
	}
	for _, name := range dirs {
		if err := os.MkdirAll(filepath.Join(own, name), 0700); err != nil {
			return err
		}
	}
	for _, name := range files {
		file, err := os.OpenFile(filepath.Join(own, name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}
	}
	for _, name := range append(append(dirs, files...), existing...) {
		if err := shareAccountEntry(filepath.Join(own, name), filepath.Join(home, name)); err != nil {
			return err
		}
	}
	if agent == "claude" {
		return prepareClaudeAccount(home, own, homes.UserHome)
	}
	return nil
}

func shareAccountEntry(source, link string) error {
	info, err := os.Stat(source)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	present, err := os.Lstat(link)
	if err == nil {
		if !present.IsDir() || present.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil
		}
		entries, err := os.ReadDir(link)
		if err != nil {
			return err
		}
		allMoved := true
		for _, entry := range entries {
			target := filepath.Join(source, entry.Name())
			if _, err := os.Lstat(target); err == nil {
				allMoved = false
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			} else if err := os.Rename(filepath.Join(link, entry.Name()), target); err != nil {
				return err
			}
		}
		if !allMoved {
			return nil
		}
		if err := os.Remove(link); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return linkAccountEntry(source, link, info.IsDir())
}

func prepareClaudeAccount(home, own, userHome string) error {
	settings := filepath.Join(home, "settings.json")
	raw, err := os.ReadFile(filepath.Join(own, "settings.json"))
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.Remove(settings); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	} else if err != nil {
		return err
	} else if err := writeAccountFile(settings, raw); err != nil {
		return err
	}
	memory := "@" + filepath.Join(own, "CLAUDE.md") + "\n"
	if err := writeAccountFile(filepath.Join(home, "CLAUDE.md"), []byte(memory)); err != nil {
		return err
	}
	path := filepath.Join(home, ".claude.json")
	saved := privatejson.Read(path)
	merged := make(map[string]json.RawMessage)
	_ = json.Unmarshal(saved, &merged)
	if merged == nil {
		merged = make(map[string]json.RawMessage)
	}
	merged["hasCompletedOnboarding"] = json.RawMessage("true")
	ownConfig := filepath.Join(userHome, ".claude.json")
	if os.Getenv("CLAUDE_CONFIG_DIR") != "" {
		ownConfig = filepath.Join(own, ".claude.json")
	}
	var original map[string]json.RawMessage
	_ = json.Unmarshal(privatejson.Read(ownConfig), &original)
	if mcp := original["mcpServers"]; len(mcp) > 0 && string(mcp) != "null" {
		merged["mcpServers"] = mcp
	}
	var ownProjects, projects map[string]map[string]json.RawMessage
	_ = json.Unmarshal(original["projects"], &ownProjects)
	_ = json.Unmarshal(merged["projects"], &projects)
	if projects == nil {
		projects = make(map[string]map[string]json.RawMessage)
	}
	for directory, fields := range ownProjects {
		for _, key := range []string{"mcpServers", "enabledMcpjsonServers", "disabledMcpjsonServers", "hasTrustDialogAccepted"} {
			if value, ok := fields[key]; ok {
				if projects[directory] == nil {
					projects[directory] = make(map[string]json.RawMessage)
				}
				projects[directory][key] = value
			}
		}
	}
	if len(projects) != 0 {
		merged["projects"], err = json.Marshal(projects)
		if err != nil {
			return err
		}
	}
	var originalConfig map[string]json.RawMessage
	_ = json.Unmarshal(saved, &originalConfig)
	mergedJSON, err := json.Marshal(merged)
	if err != nil {
		return err
	}
	originalJSON, err := json.Marshal(originalConfig)
	if err != nil {
		return err
	}
	if string(mergedJSON) == string(originalJSON) {
		return nil
	}
	return privatejson.Write(path, merged)
}
