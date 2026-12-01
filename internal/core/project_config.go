package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"helico/internal/fileops"
	"helico/internal/git"
	"helico/internal/privatejson"
	"helico/internal/protocol"
)

type projectPullRequestDefaults struct {
	Base  *string `json:"base,omitempty"`
	Draft *bool   `json:"draft,omitempty"`
}

type projectConfig struct {
	Copy        []string                    `json:"copy,omitzero"`
	Setup       *string                     `json:"setup,omitempty"`
	Check       *string                     `json:"check,omitempty"`
	PullRequest *projectPullRequestDefaults `json:"pullRequest,omitempty"`
}

type projectConfigInfo struct {
	Path    string        `json:"path"`
	Config  projectConfig `json:"config"`
	Hash    string        `json:"hash"`
	Trusted bool          `json:"trusted"`
}

const maxProjectConfigBytes = 64 * 1024

func (issues *taskParamIssues) projectConfig(raw json.RawMessage, path []any) projectConfig {
	var config projectConfig
	fields := issues.object(raw, path)
	if value := fields["copy"]; len(value) > 0 {
		config.Copy = []string{}
		issues.arrayAt(value, slices.Concat(path, []any{"copy"}), 0, 100, func(item json.RawMessage, index int) {
			if text := issues.text(item, slices.Concat(path, []any{"copy", index}), 1, 500, true); text != nil {
				config.Copy = append(config.Copy, *text)
			}
		})
	}
	if value := fields["setup"]; len(value) > 0 {
		config.Setup = issues.text(value, slices.Concat(path, []any{"setup"}), 1, 4000, true)
	}
	if value := fields["check"]; len(value) > 0 {
		config.Check = issues.text(value, slices.Concat(path, []any{"check"}), 1, 4000, true)
	}
	if value := fields["pullRequest"]; len(value) > 0 {
		pr := issues.object(value, slices.Concat(path, []any{"pullRequest"}))
		config.PullRequest = &projectPullRequestDefaults{}
		if base := pr["base"]; len(base) > 0 {
			config.PullRequest.Base = issues.text(base, slices.Concat(path, []any{"pullRequest", "base"}), 1, 500, true)
		}
		if draft := pr["draft"]; len(draft) > 0 {
			config.PullRequest.Draft = issues.boolean(draft, slices.Concat(path, []any{"pullRequest", "draft"}))
		}
	}
	return config
}

var jsonLineSeparators = regexp.MustCompile(`\\\\|\\u202[89]`)

func projectConfigHash(config projectConfig) string {
	data := new(bytes.Buffer)
	encoder := json.NewEncoder(data)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(struct {
		Setup *string `json:"setup"`
		Check *string `json:"check"`
	}{config.Setup, config.Check})
	// JSON.stringify keeps these Unicode characters in command strings.
	jsonText := jsonLineSeparators.ReplaceAllStringFunc(strings.TrimSuffix(data.String(), "\n"), func(escape string) string {
		switch escape {
		case `\u2028`:
			return "\u2028"
		case `\u2029`:
			return "\u2029"
		default:
			return escape
		}
	})
	hash := sha256.Sum256([]byte(jsonText))
	return hex.EncodeToString(hash[:])
}

func readProjectConfig(top string) (*projectConfigInfo, error) {
	if top == "" {
		return nil, nil
	}
	path := filepath.Join(top, ".helico", "project.json")
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) || err == nil && !info.Mode().IsRegular() {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Size() > maxProjectConfigBytes {
		return nil, protocol.Reject("project-config-invalid", path+" 超过 64KB")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxProjectConfigBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxProjectConfigBytes {
		return nil, protocol.Reject("project-config-invalid", path+" 超过 64KB")
	}
	var parsed json.RawMessage
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, protocol.Reject("project-config-invalid", path+": "+err.Error())
	}
	var issues taskParamIssues
	config := issues.projectConfig(parsed, []any{})
	if len(issues) > 0 {
		var messages []string
		for _, raw := range issues {
			issue := raw.(taskParamIssue)
			location := "(root)"
			if len(issue.Path) > 0 {
				parts := make([]string, len(issue.Path))
				for i, part := range issue.Path {
					parts[i] = fmt.Sprint(part)
				}
				location = strings.Join(parts, ".")
			}
			messages = append(messages, location+" "+issue.Message)
		}
		return nil, protocol.Reject("project-config-invalid", path+": "+strings.Join(messages, "; "))
	}
	return &projectConfigInfo{Path: top, Config: config, Hash: projectConfigHash(config)}, nil
}

type projectTrust struct {
	Version int               `json:"version"`
	Repos   map[string]string `json:"repos"`
}

func (s *Server) readProjectTrust() (projectTrust, error) {
	var trust projectTrust
	raw, err := os.ReadFile(filepath.Join(s.dataHome, "project-trust.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return trust, err
	}
	if json.Unmarshal(raw, &trust) != nil || trust.Version != 1 || trust.Repos == nil {
		trust = projectTrust{Version: 1, Repos: map[string]string{}}
	}
	return trust, nil
}

func (s *Server) projectConfig(top string) (*projectConfigInfo, error) {
	info, err := readProjectConfig(top)
	if err != nil || info == nil {
		return info, err
	}
	if info.Config.Setup == nil && info.Config.Check == nil {
		info.Trusted = true
		return info, nil
	}
	trust, err := s.readProjectTrust()
	if err != nil {
		return nil, err
	}
	info.Trusted = trust.Repos[top] == info.Hash
	return info, nil
}

func (s *Server) requireTrustedSetups(repos []workspaceRepo) (map[string]projectConfig, error) {
	setups := map[string]projectConfig{}
	for _, repo := range repos {
		if repo.Reference || repo.WorktreePath != nil && fileops.IsDirectory(*repo.WorktreePath) {
			continue
		}
		info, err := s.projectConfig(repo.top)
		if err != nil {
			return nil, err
		}
		if info == nil {
			continue
		}
		if !info.Trusted {
			return nil, protocol.Reject("project-config-untrusted", info.Path)
		}
		setups[info.Path] = info.Config
	}
	return setups, nil
}

func (s *Server) projectConfigCall(ctx context.Context, method string, params json.RawMessage) (any, error) {
	var issues taskParamIssues
	fields := issues.params(params)
	if fields == nil {
		return nil, issues.err()
	}
	path := issues.text(fields["path"], []any{"path"}, 1, 0, false)
	var hash *string
	var config projectConfig
	switch method {
	case "projects.trustConfig":
		hash = issues.text(fields["hash"], []any{"hash"}, 1, 200, false)
	case "projects.writeConfig":
		config = issues.projectConfig(fields["config"], []any{"config"})
	}
	if err := issues.err(); err != nil {
		return nil, err
	}
	top := git.Root(ctx, *path)
	switch method {
	case "projects.config":
		return s.projectConfig(top)
	case "projects.suggestConfig":
		return suggestProjectConfig(top), nil
	case "projects.writeConfig":
		if top == "" {
			return nil, protocol.Reject("worktree-not-git", *path+" 不是 Git 仓库，用不到项目配置")
		}
		return s.writeProjectConfig(ctx, top, config)
	}
	s.projectTrustMu.Lock()
	defer s.projectTrustMu.Unlock()
	info, err := readProjectConfig(top)
	if err != nil {
		return nil, err
	}
	if info == nil || info.Hash != *hash {
		return nil, protocol.Reject("project-config-changed", "项目配置已经变了，请重新确认")
	}
	return terminalOK, s.rememberProjectCommands(top, info.Hash)
}

// The caller holds projectTrustMu while changing the config or its trust record.
func (s *Server) rememberProjectCommands(top, hash string) error {
	trust, err := s.readProjectTrust()
	if err != nil {
		return err
	}
	trust.Repos[top] = hash
	return privatejson.Write(filepath.Join(s.dataHome, "project-trust.json"), trust)
}

func (s *Server) writeProjectConfig(ctx context.Context, top string, config projectConfig) (*projectConfigInfo, error) {
	s.projectTrustMu.Lock()
	defer s.projectTrustMu.Unlock()
	if len(config.Copy) > 1 {
		seen := make(map[string]bool)
		config.Copy = slices.DeleteFunc(config.Copy, func(path string) bool {
			duplicate := seen[path]
			seen[path] = true
			return duplicate
		})
	}
	if len(config.Copy) == 0 {
		config.Copy = nil
	}
	if config.PullRequest != nil && config.PullRequest.Base == nil && config.PullRequest.Draft == nil {
		config.PullRequest = nil
	}
	dir := filepath.Join(top, ".helico")
	target := filepath.Join(dir, "project.json")
	if len(config.Copy) == 0 && config.Setup == nil && config.Check == nil && config.PullRequest == nil {
		if info, err := os.Lstat(target); err == nil && info.IsDir() {
			return nil, protocol.Reject("project-config-invalid", target+" 是目录")
		}
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return nil, nil
	}
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(config); err != nil {
		return nil, err
	}
	if body.Len() > maxProjectConfigBytes {
		return nil, protocol.Reject("project-config-invalid", target+" 超过 64KB")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(dir, ".project.*.json")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	mode := os.FileMode(0644)
	if existing, err := os.Stat(target); err == nil && existing.Mode().IsRegular() {
		mode = existing.Mode().Perm()
	}
	if err := file.Chmod(mode); err != nil {
		return nil, err
	}
	_, err = body.WriteTo(file)
	if err := errors.Join(err, file.Close()); err != nil {
		return nil, err
	}
	if err := fileops.Rename(ctx, file.Name(), target); err != nil {
		return nil, err
	}
	hash := projectConfigHash(config)
	if config.Setup != nil || config.Check != nil {
		if err := s.rememberProjectCommands(top, hash); err != nil {
			return nil, err
		}
	}
	return s.projectConfig(top)
}
