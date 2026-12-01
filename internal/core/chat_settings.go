package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"helico/internal/privatejson"
)

type chatSettings struct {
	UnattendedMode        string            `json:"unattendedMode"`
	PromptSuggestions     bool              `json:"promptSuggestions"`
	WireLog               bool              `json:"wireLog"`
	UserBrowser           bool              `json:"userBrowser"`
	ReadHistory           bool              `json:"readHistory"`
	UserTodos             bool              `json:"userTodos"`
	KnowledgeBase         *knowledgeBase    `json:"knowledgeBase"`
	AutoArchiveDays       *int              `json:"autoArchiveDays"`
	WorktreeCleanDays     *int              `json:"worktreeCleanDays"`
	PullRequestAutoAccept bool              `json:"pullRequestAutoAccept"`
	ResetAnnouncements    bool              `json:"resetAnnouncements"`
	TitleNaming           string            `json:"titleNaming"`
	TitleModels           map[string]string `json:"titleModels"`
	DisabledAgents        []string          `json:"disabledAgents"`
	MaxConcurrentAgents   int               `json:"maxConcurrentAgents"`
	AgentConcurrency      map[string]int    `json:"agentConcurrency"`
}

const defaultWorktreeCleanDays = 7

func loadChatSettings(path string) (chatSettings, map[string]json.RawMessage, error) {
	defaultDays := defaultWorktreeCleanDays
	settings := chatSettings{UnattendedMode: "acceptEdits", PromptSuggestions: true, UserBrowser: true, ReadHistory: true, UserTodos: true, ResetAnnouncements: true, TitleNaming: "first", TitleModels: map[string]string{}}
	var saved map[string]json.RawMessage
	data, err := os.ReadFile(path)
	if err == nil {
		_ = json.Unmarshal(data, &saved)
		_ = json.Unmarshal(data, &settings)
	} else if !errors.Is(err, os.ErrNotExist) {
		return settings, nil, err
	}
	if !validTitleNaming(settings.TitleNaming) {
		settings.TitleNaming = "first"
	}
	if models, ok := parseTitleModels(saved["titleModels"]); ok {
		settings.TitleModels = models
	} else {
		settings.TitleModels = map[string]string{}
	}
	if agents, ok := parseDisabledAgents(saved["disabledAgents"]); ok {
		settings.DisabledAgents = agents
	} else {
		settings.DisabledAgents = []string{}
	}
	settings.KnowledgeBase, _ = parseKnowledgeBase(saved["knowledgeBase"])
	if settings.MaxConcurrentAgents < 1 || settings.MaxConcurrentAgents > 50 {
		settings.MaxConcurrentAgents = 20
	}
	limits, ok := parseAgentConcurrency(saved["agentConcurrency"])
	if !ok {
		limits = map[string]int{}
	}
	for _, agent := range agentKinds {
		if limits[agent] == 0 {
			limits[agent] = 6
		}
	}
	settings.AgentConcurrency = limits
	if settings.UnattendedMode != "bypass" {
		settings.UnattendedMode = "acceptEdits"
	}
	if saved == nil {
		saved = make(map[string]json.RawMessage)
	}
	for _, field := range []struct {
		name     string
		dest     **int
		fallback *int
	}{{"autoArchiveDays", &settings.AutoArchiveDays, nil}, {"worktreeCleanDays", &settings.WorktreeCleanDays, &defaultDays}} {
		*field.dest = field.fallback
		if raw, ok := saved[field.name]; ok {
			value, valid := parseMaintenanceDays(raw)
			if valid {
				*field.dest = value
			}
		}
	}
	return settings, saved, nil
}

func validTitleNaming(mode string) bool {
	return mode == "off" || mode == "first" || mode == "latest"
}

func parseTitleModels(raw json.RawMessage) (map[string]string, bool) {
	var models map[string]string
	if json.Unmarshal(raw, &models) != nil || models == nil {
		return nil, false
	}
	for agent, model := range models {
		model = strings.TrimSpace(model)
		if !slices.Contains(agentKinds, agent) || model == "" || textLength(model) > 200 {
			return nil, false
		}
		models[agent] = model
	}
	return models, true
}

func parseDisabledAgents(raw json.RawMessage) ([]string, bool) {
	var agents []string
	if json.Unmarshal(raw, &agents) != nil || agents == nil {
		return nil, false
	}
	for _, agent := range agents {
		if !slices.Contains(agentKinds, agent) {
			return nil, false
		}
	}
	return agents, true
}

func parseAgentConcurrency(raw json.RawMessage) (map[string]int, bool) {
	var limits map[string]int
	if json.Unmarshal(raw, &limits) != nil || limits == nil {
		return nil, false
	}
	for agent, max := range limits {
		if !slices.Contains(agentKinds, agent) || max < 1 || max > 50 {
			return nil, false
		}
	}
	return limits, true
}

func parseMaintenanceDays(raw json.RawMessage) (*int, bool) {
	var value *int
	if json.Unmarshal(raw, &value) != nil || value != nil && (*value < 1 || *value > 365) {
		return nil, false
	}
	return value, true
}

func (s *Server) chatSettingsCall(method string, raw json.RawMessage) (any, error) {
	var patch map[string]json.RawMessage
	if method == "system.chatSettings" {
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
	} else {
		if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
			raw = json.RawMessage("{}")
		}
		var err error
		patch, err = object(raw)
		if err != nil {
			return nil, invalid("expected an object")
		}
	}

	if patch["promptSuggestions"] != nil {
		s.promptSuggestionsMu.Lock()
		defer s.promptSuggestionsMu.Unlock()
	}
	var suggestionsChanged bool
	s.chatSettingsMu.Lock()
	defer func() {
		s.chatSettingsMu.Unlock()
		if suggestionsChanged {
			s.updateClaudePromptSuggestions()
		}
	}()
	path := filepath.Join(s.dataHome, "chat-settings.json")
	settings, saved, err := loadChatSettings(path)
	if err != nil || method == "system.chatSettings" {
		return settings, err
	}
	announcementsWereOn, previousTitleNaming := settings.ResetAnnouncements, settings.TitleNaming
	for _, field := range []struct {
		name string
		dest *bool
	}{{"promptSuggestions", &settings.PromptSuggestions}, {"wireLog", &settings.WireLog}, {"userBrowser", &settings.UserBrowser}, {"readHistory", &settings.ReadHistory}, {"userTodos", &settings.UserTodos},
		{"pullRequestAutoAccept", &settings.PullRequestAutoAccept}, {"resetAnnouncements", &settings.ResetAnnouncements}} {
		raw, ok := patch[field.name]
		if !ok {
			continue
		}
		var value *bool
		if json.Unmarshal(raw, &value) != nil || value == nil {
			return nil, invalid(field.name + " must be a boolean")
		}
		*field.dest = *value
		saved[field.name] = raw
	}
	if raw, ok := patch["unattendedMode"]; ok {
		var mode string
		if json.Unmarshal(raw, &mode) != nil || mode != "acceptEdits" && mode != "bypass" {
			return nil, invalid("invalid unattended mode")
		}
		settings.UnattendedMode, saved["unattendedMode"] = mode, raw
	}
	if raw, ok := patch["titleNaming"]; ok {
		var mode string
		if json.Unmarshal(raw, &mode) != nil || !validTitleNaming(mode) {
			return nil, invalid("invalid title naming mode")
		}
		settings.TitleNaming, saved["titleNaming"] = mode, raw
	}
	if raw, ok := patch["titleModels"]; ok {
		models, valid := parseTitleModels(raw)
		if !valid {
			return nil, invalid("invalid title models")
		}
		settings.TitleModels, saved["titleModels"] = models, encodeJSON(models)
	}
	if raw, ok := patch["knowledgeBase"]; ok {
		base, valid := parseKnowledgeBase(raw)
		if !valid {
			return nil, invalid("invalid knowledge base")
		}
		if previous := settings.KnowledgeBase; base != nil && base.Kind == "" && previous != nil && base.Path == previous.Path {
			base.Kind = previous.Kind
		}
		settings.KnowledgeBase, saved["knowledgeBase"] = base, encodeJSON(base)
	}
	if raw, ok := patch["disabledAgents"]; ok {
		agents, valid := parseDisabledAgents(raw)
		if !valid {
			return nil, invalid("invalid disabled agents")
		}
		settings.DisabledAgents, saved["disabledAgents"] = agents, encodeJSON(agents)
	}
	if raw, ok := patch["maxConcurrentAgents"]; ok {
		var max int
		if json.Unmarshal(raw, &max) != nil || max < 1 || max > 50 {
			return nil, invalid("invalid agent concurrency limit")
		}
		settings.MaxConcurrentAgents, saved["maxConcurrentAgents"] = max, raw
	}
	if raw, ok := patch["agentConcurrency"]; ok {
		limits, valid := parseAgentConcurrency(raw)
		if !valid {
			return nil, invalid("invalid per-agent concurrency limits")
		}
		for agent, max := range limits {
			settings.AgentConcurrency[agent] = max
		}
		saved["agentConcurrency"] = encodeJSON(settings.AgentConcurrency)
	}
	changedMaintenance := false
	for _, field := range []struct {
		name string
		dest **int
	}{{"autoArchiveDays", &settings.AutoArchiveDays}, {"worktreeCleanDays", &settings.WorktreeCleanDays}} {
		if raw, ok := patch[field.name]; ok {
			value, valid := parseMaintenanceDays(raw)
			if !valid {
				return nil, invalid(field.name + " must be null or an integer from 1 to 365")
			}
			*field.dest, saved[field.name] = value, raw
			changedMaintenance = true
		}
	}
	saved["version"] = json.RawMessage("1")
	if err := privatejson.Write(path, saved); err != nil {
		return nil, err
	}
	if patch["promptSuggestions"] != nil {
		suggestionsChanged = s.promptSuggestions.Swap(settings.PromptSuggestions) != settings.PromptSuggestions
	}
	s.wire.mu.Lock()
	s.wire.enabled.Store(settings.WireLog)
	s.wire.mu.Unlock()
	if settings.TitleNaming != previousTitleNaming {
		s.titleSettingsRevision++
	}
	s.broadcast("system.chatSettingsChanged", map[string]chatSettings{"settings": settings})
	if patch["maxConcurrentAgents"] != nil || patch["agentConcurrency"] != nil {
		s.wakeAgentDelegation()
	}
	if announcementsWereOn != settings.ResetAnnouncements {
		if !settings.ResetAnnouncements {
			s.agentUsage.announcements.forget.Store(true)
			s.updateResetAnnouncements(map[string]*usageGlobalResets{"codex": nil, "claude": nil, "cursor": nil})
		}
		s.wakeResetAnnouncements()
	}
	if changedMaintenance {
		select {
		case s.worktreeMaintenanceWake <- struct{}{}:
		default:
		}
	}
	return settings, nil
}

// Existing installations keep their saved permission mode. The original app
// initializes new data directories to bypass for unattended runs.
func (s *Server) initializeScheduledRunSettings() {
	s.chatSettingsMu.Lock()
	defer s.chatSettingsMu.Unlock()
	path := filepath.Join(s.dataHome, "chat-settings.json")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		saved := map[string]any{"version": 1, "unattendedMode": "bypass"}
		if err := privatejson.Write(path, saved); err != nil {
			log.Printf("save initial unattended mode: %v", err)
		}
	}
}
