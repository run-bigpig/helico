package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/google/uuid"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"helico/internal/protocol"
	"helico/internal/store"
)

type agentProfile struct {
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	Description      string            `json:"description"`
	Instructions     string            `json:"instructions"`
	Agent            string            `json:"agent"`
	Model            *string           `json:"model"`
	Effort           *string           `json:"effort"`
	ModelProvider    *string           `json:"modelProvider"`
	Capability       string            `json:"capability"`
	DelegationMode   *string           `json:"delegationMode"`
	Skills           []json.RawMessage `json:"skills"`
	MCPServers       []string          `json:"mcpServers"`
	CallableProfiles []string          `json:"callableProfiles"`
	CallableSquads   []string          `json:"callableSquads"`
	Audience         string            `json:"audience"`
	ArchivedAt       *int64            `json:"archivedAt"`
	CreatedAt        int64             `json:"createdAt"`
	UpdatedAt        int64             `json:"updatedAt"`
}

var (
	agentProfileProviderID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	agentProfileSkillSlug  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
)

func (p agentProfile) forChannels() bool { return p.Audience == "channels" || p.Audience == "both" }

func defaultAgentProfile() agentProfile {
	return agentProfile{Capability: "readOnly", Audience: "user", CallableProfiles: []string{}, CallableSquads: []string{}}
}

func readAgentProfile(raw json.RawMessage) (agentProfile, error) {
	profile := defaultAgentProfile()
	err := json.Unmarshal(raw, &profile)
	return profile, err
}

func (s *Server) readAgentProfile(ctx context.Context, id string) (agentProfile, error) {
	raw, err := s.db.AgentProfile(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return agentProfile{}, protocol.Reject("agent-profile-not-found", "the agent is gone")
	}
	if err != nil {
		return agentProfile{}, err
	}
	return readAgentProfile(raw)
}

func (s *Server) agentProfilesCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "agentProfiles.list" {
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
		return s.listAgentProfiles(ctx)
	}
	if method == "agentProfiles.available" {
		input, err := parseConversationQuery(raw, false)
		if err != nil {
			return nil, err
		}
		parent, err := s.db.Conversation(ctx, input.ID)
		if err != nil {
			return nil, err
		}
		allowed, err := s.canDelegate(ctx, parent)
		if err != nil || !allowed {
			return []agentProfile{}, err
		}
		settings, _, err := loadChatSettings(filepath.Join(s.dataHome, "chat-settings.json"))
		if err != nil {
			return nil, err
		}
		return s.availableAgentProfiles(ctx, parent, settings.DisabledAgents)
	}
	var issues taskParamIssues
	params := issues.params(raw)
	if params == nil {
		return nil, issues.err()
	}
	// A profile and any channels referring to it are checked together.
	s.profileWrites.Lock()
	defer s.profileWrites.Unlock()
	switch method {
	case "agentProfiles.save":
		return s.saveAgentProfile(ctx, params)
	case "agentProfiles.archive":
		id := issues.format(params["id"], []any{"id"}, taskParamUUID, "uuid")
		archived := issues.boolean(params["archived"], []any{"archived"})
		if err := issues.err(); err != nil {
			return nil, err
		}
		return s.archiveAgentProfile(ctx, id, *archived)
	}
	return nil, protocol.Reject("method-not-found", method)
}

func (s *Server) listAgentProfiles(ctx context.Context) ([]agentProfile, error) {
	rows, err := s.db.AgentProfiles(ctx)
	if err != nil {
		return nil, err
	}
	profiles := make([]agentProfile, 0, len(rows))
	for _, row := range rows {
		profile, err := readAgentProfile(row)
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, profile)
	}
	return profiles, nil
}

func (s *Server) canDelegate(ctx context.Context, parent store.Conversation) (bool, error) {
	if parent.ArchivedAt != nil || parent.ParentConversationID != nil || parent.DiscussionID != nil ||
		parent.SquadRunID != nil || parent.RoutineID != nil || parent.HelperOf != nil ||
		len(parent.Channel) > 0 && string(parent.Channel) != "null" {
		return false, nil
	}
	if parent.TaskID == nil {
		return true, nil
	}
	task, err := s.db.Task(ctx, *parent.TaskID)
	return err == nil && task.SquadID == nil && task.Status != protocol.Abandoned, err
}

func (s *Server) availableAgentProfiles(ctx context.Context, parent store.Conversation, disabled []string) ([]agentProfile, error) {
	available := []agentProfile{}
	var caller *agentProfile
	if len(parent.Profile) != 0 && string(parent.Profile) != "null" {
		profile, err := readAgentProfile(parent.Profile)
		if err != nil {
			return nil, err
		}
		caller = &profile
	}
	profiles, err := s.listAgentProfiles(ctx)
	if err != nil {
		return nil, err
	}
	for _, profile := range profiles {
		if profile.ArchivedAt != nil || profile.Audience == "channels" || slices.Contains(disabled, profile.Agent) {
			continue
		}
		if caller != nil && (profile.ID == caller.ID || !slices.Contains(caller.CallableProfiles, profile.ID)) {
			continue
		}
		available = append(available, profile)
	}
	return available, nil
}

func parseDelegationList(raw json.RawMessage) (string, bool, error) {
	var issues taskParamIssues
	fields := issues.params(raw)
	if fields == nil {
		return "", false, issues.err()
	}
	id := issues.format(fields["id"], []any{"id"}, taskParamUUID, "uuid")
	read := false
	if flag, exists := fields["read"]; exists {
		read = isTrue(issues.boolean(flag, []any{"read"}))
	}
	return id, read, issues.err()
}

func (s *Server) listAgentCalls(ctx context.Context, raw json.RawMessage) ([]json.RawMessage, error) {
	id, read, err := parseDelegationList(raw)
	if err != nil {
		return nil, err
	}
	if _, err := s.db.Conversation(ctx, id); err != nil {
		return nil, err
	}
	if read {
		s.agentDelegation.mu.Lock()
		defer s.agentDelegation.mu.Unlock()
	}
	calls, changed, err := s.db.AgentCalls(ctx, id, read)
	if err != nil {
		return nil, err
	}
	for i, call := range calls {
		calls[i], err = agentCallRPCRecord(call)
		if err != nil {
			return nil, err
		}
	}
	for i, call := range changed {
		changed[i], err = agentCallRPCRecord(call)
		if err != nil {
			return nil, err
		}
	}
	for _, call := range changed {
		s.broadcast("agentCalls.changed", map[string]json.RawMessage{"call": call})
	}
	return calls, nil
}

func agentCallRPCRecord(raw json.RawMessage) (json.RawMessage, error) {
	// Old records can omit the workspace fields and optional waiting state.
	var value struct {
		agentCallRecord
		Profile json.RawMessage `json:"profile"`
		Waiting json.RawMessage `json:"waiting,omitempty"`
	}
	value.Workspace = "shared"
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	profile, err := readAgentProfile(value.Profile)
	if err != nil {
		return nil, err
	}
	value.Profile = encodeJSON(profile)
	return encodeJSON(value), nil
}

func parseAgentProfileFields(params map[string]json.RawMessage) (agentProfile, error) {
	var issues taskParamIssues
	profile := defaultAgentProfile()
	for _, field := range []struct {
		key          string
		dest         *string
		minimum, max int
	}{{"name", &profile.Name, 1, 60}, {"description", &profile.Description, 0, 2000}, {"instructions", &profile.Instructions, 0, 20_000}} {
		raw := params[field.key]
		if len(raw) == 0 && field.minimum == 0 {
			continue
		}
		if value := issues.text(raw, []any{field.key}, field.minimum, field.max, true); value != nil {
			*field.dest = *value
		}
	}
	profile.Agent = issues.enum(params["agent"], []any{"agent"}, agentKinds)
	present := func(key string) bool {
		return len(params[key]) != 0 && string(params[key]) != "null"
	}
	if present("model") {
		profile.Model = issues.text(params["model"], []any{"model"}, 1, 200, true)
	}
	if present("effort") {
		profile.Effort = issues.text(params["effort"], []any{"effort"}, 1, 200, true)
	}
	if present("modelProvider") {
		profile.ModelProvider = new(issues.format(params["modelProvider"], []any{"modelProvider"}, agentProfileProviderID, "regex"))
	}
	if raw := params["capability"]; len(raw) != 0 {
		profile.Capability = issues.enum(raw, []any{"capability"}, []string{"readOnly", "develop"})
	}
	if present("delegationMode") {
		profile.DelegationMode = new(issues.enum(params["delegationMode"], []any{"delegationMode"}, []string{"ask", "acceptEdits", "auto", "bypass"}))
	}
	if present("skills") {
		profile.Skills = []json.RawMessage{}
		issues.array(params["skills"], "skills", 0, 100, func(raw json.RawMessage, index int) {
			fields := issues.object(raw, []any{"skills", index})
			if fields != nil {
				repo := issues.format(fields["repo"], []any{"skills", index, "repo"}, agentProfileSkillSlug, "regex")
				skill := issues.format(fields["skill"], []any{"skills", index, "skill"}, agentProfileSkillSlug, "regex")
				profile.Skills = append(profile.Skills, encodeJSON(map[string]string{"repo": repo, "skill": skill}))
			}
		})
	}
	if present("mcpServers") {
		profile.MCPServers = []string{}
		issues.array(params["mcpServers"], "mcpServers", 0, 100, func(raw json.RawMessage, index int) {
			if value := issues.text(raw, []any{"mcpServers", index}, 1, 200, false); value != nil {
				profile.MCPServers = append(profile.MCPServers, *value)
			}
		})
	}
	for _, field := range []struct {
		key  string
		dest *[]string
	}{{"callableProfiles", &profile.CallableProfiles}, {"callableSquads", &profile.CallableSquads}} {
		if raw := params[field.key]; len(raw) != 0 {
			issues.array(raw, field.key, 0, 100, func(item json.RawMessage, index int) {
				*field.dest = append(*field.dest, issues.format(item, []any{field.key, index}, taskParamUUID, "uuid"))
			})
		}
	}
	if raw := params["audience"]; len(raw) != 0 {
		profile.Audience = issues.enum(raw, []any{"audience"}, []string{"user", "channels", "both"})
	}
	if raw := params["id"]; len(raw) != 0 {
		profile.ID = issues.format(raw, []any{"id"}, taskParamUUID, "uuid")
	}
	return profile, issues.err()
}

func (s *Server) profileForUpdate(ctx context.Context, id string) (agentProfile, error) {
	profile, err := s.readAgentProfile(ctx, id)
	if rejectionReason(err) == "agent-profile-not-found" {
		err = protocol.Reject("profile-not-found", "智能体不存在")
	}
	return profile, err
}

func (s *Server) saveAgentProfile(ctx context.Context, params map[string]json.RawMessage) (agentProfile, error) {
	profile, err := parseAgentProfileFields(params)
	if err != nil {
		return profile, err
	}
	all, err := s.db.AgentProfiles(ctx)
	if err != nil {
		return profile, err
	}
	lower := cases.Lower(language.Und)
	name := lower.String(profile.Name)
	for _, raw := range all {
		other, err := readAgentProfile(raw)
		if err == nil && other.ID != profile.ID && lower.String(other.Name) == name {
			return profile, protocol.Reject("profile-name-taken", "已有同名智能体")
		}
	}
	for _, target := range profile.CallableProfiles {
		if target == profile.ID {
			return profile, protocol.Reject("profile-self-call", "不能调用自己")
		}
		targetProfile, err := s.profileForUpdate(ctx, target)
		if err != nil {
			return profile, err
		}
		if targetProfile.ArchivedAt != nil {
			return profile, protocol.Reject("profile-archived", "智能体已归档")
		}
		if targetProfile.Audience == "channels" {
			return profile, protocol.Reject("profile-for-channels", "这个智能体只在聊天平台上回答，不能用在会话、委派或团队里")
		}
	}
	if profile.forChannels() && !channelAgent(profile.Agent) {
		return profile, protocol.Reject("agent-no-lockdown", discussingAgentLabel(profile.Agent)+" 不能接入聊天平台")
	}
	if profile.Capability == "readOnly" {
		profile.DelegationMode = nil
	}
	now := time.Now().UnixMilli()
	profile.UpdatedAt = now
	if profile.ID == "" {
		profile.ID, profile.ArchivedAt, profile.CreatedAt = uuid.NewString(), nil, now
	} else {
		if !profile.forChannels() {
			connected, err := s.db.AgentProfileHasChannels(ctx, profile.ID)
			if err != nil {
				return profile, err
			}
			if connected {
				return profile, protocol.Reject("profile-has-channels", "先移除这个智能体的聊天平台接入")
			}
		}
		previous, err := s.profileForUpdate(ctx, profile.ID)
		if err != nil {
			return profile, err
		}
		profile.ArchivedAt, profile.CreatedAt = previous.ArchivedAt, previous.CreatedAt
	}
	return s.storeAgentProfile(ctx, profile)
}

func (s *Server) archiveAgentProfile(ctx context.Context, id string, archived bool) (agentProfile, error) {
	if archived {
		connected, err := s.db.AgentProfileHasChannels(ctx, id)
		if err != nil {
			return agentProfile{}, err
		}
		if connected {
			return agentProfile{}, protocol.Reject("profile-has-channels", "先移除这个智能体的聊天平台接入")
		}
	}
	profile, err := s.profileForUpdate(ctx, id)
	if err != nil {
		return profile, err
	}
	now := time.Now().UnixMilli()
	profile.UpdatedAt = now
	profile.ArchivedAt = nil
	if archived {
		profile.ArchivedAt = &now
	}
	return s.storeAgentProfile(ctx, profile)
}

func (s *Server) storeAgentProfile(ctx context.Context, profile agentProfile) (agentProfile, error) {
	if err := s.db.SaveAgentProfile(ctx, profile.ID, encodeJSON(profile)); err != nil {
		return profile, err
	}
	s.broadcast("agentProfiles.changed", map[string]any{"profile": profile})
	return profile, nil
}
