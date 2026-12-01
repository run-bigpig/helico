package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/git"
	"helico/internal/protocol"
	"helico/internal/store"
)

type channelDescription struct {
	store.SavedChannel
	Stored []string `json:"stored"`
	State  string   `json:"state"`
	Error  *string  `json:"error"`
}

type channelCredential struct{ key, prefix string }

func channelCredentialKeys(platform string) []channelCredential {
	switch platform {
	case "slack":
		return []channelCredential{{"appToken", "xapp-"}, {"botToken", "xoxb-"}}
	case "feishu", "lark":
		return []channelCredential{{"appId", "cli_"}, {"appSecret", ""}}
	case "dingtalk":
		return []channelCredential{{"appId", "ding"}, {"appSecret", ""}}
	}
	return nil
}

func hasChannelCredentials(platform string, payload map[string]string) bool {
	keys := channelCredentialKeys(platform)
	if len(keys) == 0 {
		return false
	}
	for _, field := range keys {
		if payload[field.key] == "" {
			return false
		}
	}
	return true
}

func (c *channelService) channelCredentials(channel store.SavedChannel) (map[string]string, error) {
	credential, err := c.credentials.Get("channel-"+channel.Platform, channel.ID)
	if err != nil || credential == nil {
		return nil, err
	}
	payload := map[string]string{}
	for _, key := range channelCredentialKeys(channel.Platform) {
		if value := credential.Payload[key.key]; value != "" {
			payload[key.key] = value
		}
	}
	return payload, nil
}

func channelUUID(id string) bool { return len(id) == 36 && uuid.Validate(id) == nil }

func (s *Server) channelCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "channels.readiness" {
		return s.channelReadiness(ctx), nil
	}
	c := s.channels.Load()
	if c == nil {
		return nil, protocol.Reject("channels-unavailable", "the channel gateway is unavailable")
	}
	switch method {
	case "channels.list", "channels.requests", "channels.toolCalls":
		return c.query(ctx, method, raw)
	}
	params, err := object(raw)
	if err != nil {
		return nil, invalid("expected an object")
	}
	var input struct {
		ID, ProfileID, ChannelID, RequestID string
		Before                              *int64
		Limit                               *int
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return nil, invalid("invalid channel parameters")
	}
	switch method {
	case "channels.save":
		return c.save(ctx, raw, params)
	case "channels.remove":
		if !channelUUID(input.ID) {
			return nil, invalid("id must be a UUID")
		}
		return c.remove(ctx, input.ID)
	}
	return nil, protocol.Reject("method-not-found", method)
}

func (c *channelService) query(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var issues taskParamIssues
	params := issues.params(raw)
	if params == nil {
		return nil, issues.err()
	}
	switch method {
	case "channels.list":
		var profileID string
		if value, exists := params["profileId"]; exists {
			profileID = issues.format(value, []any{"profileId"}, taskParamUUID, "uuid")
		}
		if err := issues.err(); err != nil {
			return nil, err
		}
		return c.list(ctx, profileID)
	case "channels.requests":
		channelID := issues.format(params["channelId"], []any{"channelId"}, taskParamUUID, "uuid")
		limit, before := 50, float64(1<<53-1)
		if value, exists := params["before"]; exists {
			before, _ = issues.number(value, []any{"before"})
		}
		if value, exists := params["limit"]; exists {
			limit = int(issues.integer(value, []any{"limit"}, 1, 200))
		}
		if err := issues.err(); err != nil {
			return nil, err
		}
		items, err := c.server.db.ChannelRequests(ctx, channelID, before, limit)
		if err != nil {
			return nil, err
		}
		var next *int64
		if len(items) == limit {
			next = &items[len(items)-1].CreatedAt
		}
		return map[string]any{"items": items, "before": next}, nil
	case "channels.toolCalls":
		requestID := issues.format(params["requestId"], []any{"requestId"}, taskParamUUID, "uuid")
		if err := issues.err(); err != nil {
			return nil, err
		}
		return c.server.db.ChannelToolCalls(ctx, requestID)
	}
	return nil, protocol.Reject("method-not-found", method)
}

func (c *channelService) list(ctx context.Context, profileID string) ([]channelDescription, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, err := c.server.db.Channels(ctx)
	if err != nil {
		return nil, err
	}
	list := []channelDescription{}
	for _, channel := range saved {
		if (profileID != "" && channel.ProfileID != profileID) || len(channelCredentialKeys(channel.Platform)) == 0 {
			continue
		}
		view, err := c.describe(channel)
		if err != nil {
			return nil, err
		}
		list = append(list, view)
	}
	return list, nil
}

func (c *channelService) describe(channel store.SavedChannel) (channelDescription, error) {
	view := channelDescription{SavedChannel: channel, Stored: []string{}, State: "off"}
	payload, err := c.channelCredentials(channel)
	if err != nil {
		return view, err
	}
	for _, item := range channelCredentialKeys(channel.Platform) {
		if payload[item.key] != "" {
			view.Stored = append(view.Stored, item.key)
		}
	}
	if channel.Enabled && hasChannelCredentials(channel.Platform, payload) {
		view.State = "connecting"
		if state, ok := c.states[channel.ID]; ok {
			view.State, view.Error = state.State, state.Error
		}
	}
	return view, nil
}

func (c *channelService) notify() {
	if list, err := c.list(c.server.ctx, ""); err == nil {
		c.server.broadcast("channels.changed", map[string]any{"channels": list})
	}
}

func (c *channelService) save(ctx context.Context, raw json.RawMessage, fields map[string]json.RawMessage) (channelDescription, error) {
	c.server.profileWrites.Lock()
	view, err := c.saveLocked(ctx, raw, fields)
	c.server.profileWrites.Unlock()
	if err == nil {
		c.changed()
		c.notify()
	}
	return view, err
}

func (c *channelService) saveLocked(ctx context.Context, raw json.RawMessage, fields map[string]json.RawMessage) (channelDescription, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now().UnixMilli()
	input := struct {
		store.SavedChannel
		Credentials map[string]*string
	}{SavedChannel: store.SavedChannel{ChannelSettings: store.DefaultChannelSettings()}}
	if json.Unmarshal(raw, &input) != nil || !channelUUID(input.ProfileID) ||
		fields["id"] != nil && !channelUUID(input.ID) || len(channelCredentialKeys(input.Platform)) == 0 {
		return channelDescription{}, invalid("expected a profile UUID and a supported platform")
	}
	for _, field := range []string{"enabled", "projectPaths", "allowedUsers", "allowedPlaces", "allowDirect", "allowTaskCreation",
		"dailyPerUser", "dailyTotal", "maxConcurrent", "turnTimeoutSec", "credentials"} {
		if string(fields[field]) == "null" {
			return channelDescription{}, invalid(field + " cannot be null")
		}
	}
	next := input.SavedChannel
	next.CreatedAt, next.UpdatedAt = now, now
	next.Tenant, next.TenantName, next.BotUserID = nil, nil, nil
	if next.DailyPerUser < 1 || next.DailyPerUser > 500 || next.DailyTotal < 1 || next.DailyTotal > 10_000 ||
		next.MaxConcurrent < 1 || next.MaxConcurrent > 5 || next.TurnTimeoutSec < 30 || next.TurnTimeoutSec > 1800 {
		return channelDescription{}, invalid("invalid quota, concurrency or turn timeout")
	}
	// MAX_TASK_REPOS is shared with the task form in the retained WebView.
	if len(next.ProjectPaths) > protocol.MaxTaskRepos || len(next.AllowedUsers) > 500 || len(next.AllowedPlaces) > 200 {
		return channelDescription{}, invalid("channel settings contain too many entries")
	}
	for _, values := range [][]string{next.ProjectPaths, next.AllowedUsers, next.AllowedPlaces} {
		for i, entry := range values {
			entry = strings.TrimSpace(entry)
			if entry == "" || protocol.ClipText(entry, 2000) != entry {
				return channelDescription{}, invalid("channel settings contain an invalid entry")
			}
			values[i] = entry
		}
	}
	for _, values := range [][]string{next.AllowedUsers, next.AllowedPlaces} {
		for _, entry := range values {
			if protocol.ClipText(entry, 200) != entry {
				return channelDescription{}, invalid("platform IDs are limited to 200 characters")
			}
		}
	}
	next.ProjectPaths = uniqueChannelSettings(next.ProjectPaths)
	next.AllowedUsers = uniqueChannelSettings(next.AllowedUsers)
	next.AllowedPlaces = uniqueChannelSettings(next.AllowedPlaces)
	var previous store.SavedChannel
	if next.ID != "" {
		var err error
		previous, err = c.server.db.Channel(ctx, next.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return channelDescription{}, protocol.Reject("channel-not-found", "channel does not exist")
		}
		if err != nil {
			return channelDescription{}, err
		}
		if previous.Platform != next.Platform || previous.ProfileID != next.ProfileID {
			return channelDescription{}, invalid("a channel keeps its agent and its platform")
		}
		next.CreatedAt = previous.CreatedAt
		if fields["allowTaskCreation"] == nil {
			next.AllowTaskCreation = previous.AllowTaskCreation
		}
	} else {
		next.ID = uuid.NewString()
	}
	profile, err := c.server.readAgentProfile(ctx, next.ProfileID)
	if err != nil {
		return channelDescription{}, err
	}
	if profile.ArchivedAt != nil {
		return channelDescription{}, protocol.Reject("agent-profile-not-found", "the agent is gone")
	}
	if !profile.forChannels() {
		return channelDescription{}, protocol.Reject("profile-not-for-channels", "the agent is not set to answer from chat platforms")
	}
	if !channelAgent(profile.Agent) {
		return channelDescription{}, protocol.Reject("agent-no-lockdown", "the agent cannot answer from a chat platform")
	}
	if len(next.ProjectPaths) != 0 {
		recent, err := c.server.db.RecentProjects(ctx)
		if err != nil {
			return channelDescription{}, err
		}
		for _, project := range next.ProjectPaths {
			if !slices.Contains(recent, project) && !slices.Contains(previous.ProjectPaths, project) {
				return channelDescription{}, protocol.Reject("channel-project-not-recent", project)
			}
			if git.Root(ctx, project) == "" {
				return channelDescription{}, protocol.Reject("worktree-not-git", project)
			}
		}
	}

	provider := "channel-" + next.Platform
	original, err := c.credentials.Get(provider, next.ID)
	if err != nil {
		return channelDescription{}, err
	}
	kept := map[string]string{}
	if original != nil {
		kept = original.Payload
	}
	for key := range input.Credentials {
		if !slices.Contains([]string{"appToken", "botToken", "appId", "appSecret"}, key) {
			return channelDescription{}, invalid("invalid channel credential key")
		}
	}
	payload := maps.Clone(kept)
	for _, field := range channelCredentialKeys(next.Platform) {
		if given := input.Credentials[field.key]; given != nil {
			secret := strings.TrimSpace(*given)
			if secret == "" || protocol.ClipText(secret, 500) != secret || !strings.HasPrefix(secret, field.prefix) {
				return channelDescription{}, protocol.Reject("channel-credential-invalid", field.key)
			}
			payload[field.key] = secret
		}
	}
	changedCredentials := !maps.Equal(payload, kept)
	if !changedCredentials {
		next.Tenant, next.TenantName, next.BotUserID = previous.Tenant, previous.TenantName, previous.BotUserID
	} else {
		record := &store.CredentialRecord{Credential: store.Credential{Kind: "channel", Payload: payload}, UpdatedAt: now}
		if err := c.credentials.Set(provider, next.ID, record); err != nil {
			return channelDescription{}, err
		}
	}
	if err := c.server.db.SaveChannel(ctx, next); err != nil {
		if changedCredentials {
			err = errors.Join(err, c.credentials.Set(provider, next.ID, original))
		}
		return channelDescription{}, err
	}
	if changedCredentials || next.Enabled != previous.Enabled {
		delete(c.states, next.ID)
		delete(c.matching, next.ID)
	}
	return c.describe(next)
}

func uniqueChannelSettings(values []string) []string {
	seen := map[string]bool{}
	unique := make([]string, 0, len(values))
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			unique = append(unique, value)
		}
	}
	return unique
}

func channelAgent(agent string) bool {
	return slices.Contains([]string{"claude", "codex", "pi"}, agent)
}

func (c *channelService) remove(ctx context.Context, id string) ([]channelDescription, error) {
	c.mu.Lock()
	channel, err := c.server.db.Channel(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		err = protocol.Reject("channel-not-found", "channel does not exist")
	}
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	provider := "channel-" + channel.Platform
	credential, err := c.credentials.Get(provider, id)
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if err := c.credentials.Set(provider, id, nil); err != nil {
		c.mu.Unlock()
		return nil, err
	}
	conversations, err := c.server.db.RemoveChannel(ctx, id)
	if err != nil {
		err = errors.Join(err, c.credentials.Set(provider, id, credential))
		c.mu.Unlock()
		return nil, err
	}
	delete(c.states, id)
	delete(c.matching, id)
	for _, conversation := range conversations {
		if cancel := c.turns[conversation]; cancel != nil {
			cancel()
		}
	}
	c.mu.Unlock()
	for _, id := range conversations {
		if channelUUID(id) {
			_ = c.server.deleteChannelConversation(ctx, id)
		}
	}
	c.changed()
	c.notify()
	return c.list(ctx, "")
}
