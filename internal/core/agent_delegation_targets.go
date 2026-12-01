package core

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type delegationQuota struct {
	State  string       `json:"state"`
	Window *usageWindow `json:"window"`
	Stale  bool         `json:"stale"`
}

type delegationTarget struct {
	ProfileID     *string         `json:"profileId"`
	Name          string          `json:"name"`
	Description   string          `json:"description"`
	Agent         string          `json:"agent"`
	Capability    *string         `json:"capability"`
	ReadOnly      bool            `json:"readOnly"`
	Quota         delegationQuota `json:"quota"`
	ModelProvider *string         `json:"modelProvider"`
}

func (s *Server) agentDelegationTargets(ctx context.Context, raw json.RawMessage) ([]delegationTarget, error) {
	var input struct{ ID string }
	if json.Unmarshal(raw, &input) != nil || !channelUUID(input.ID) {
		return nil, invalid("expected a conversation ID")
	}
	parent, err := s.db.Conversation(ctx, input.ID)
	if err != nil {
		return nil, err
	}
	targets := []delegationTarget{}
	allowed, err := s.canDelegate(ctx, parent)
	if err != nil || !allowed {
		return targets, err
	}
	settings, _, err := loadChatSettings(filepath.Join(s.dataHome, "chat-settings.json"))
	if err != nil {
		return nil, err
	}
	profiles, err := s.availableAgentProfiles(ctx, parent, settings.DisabledAgents)
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	for _, profile := range profiles {
		targets = append(targets, delegationTarget{ProfileID: &profile.ID, Name: profile.Name, Description: profile.Description,
			Agent: profile.Agent, Capability: &profile.Capability, ReadOnly: agentDelegationReadOnly(profile.Agent),
			Quota: s.agentDelegationQuota(profile.Agent, profile.Model, profile.ModelProvider, now)})
	}
	if len(parent.Profile) > 0 && string(parent.Profile) != "null" {
		return targets, nil
	}
	direct, err := s.readyDelegationAgents(settings.DisabledAgents, now)
	return append(targets, direct...), err
}

func agentDelegationReadOnly(agent string) bool {
	return agent != "antigravity" && agent != "codebuddy" && agent != "gemini"
}

func (s *Server) readyDelegationAgents(disabled []string, now int64) ([]delegationTarget, error) {
	s.environmentMu.Lock()
	environment := s.environment
	s.environmentMu.Unlock()
	if environment == nil {
		return nil, nil
	}
	file, err := s.readModelProviders()
	if err != nil {
		return nil, err
	}
	providers := s.listModelProviders(file)
	var targets []delegationTarget
	for _, agent := range agentKinds {
		index := slices.IndexFunc(environment.Checks, func(check environmentCheck) bool { return check.Tool == agent })
		if index < 0 || slices.Contains(disabled, agent) {
			continue
		}
		check := environment.Checks[index]
		if check.Status != "ok" || check.Problem != "" {
			continue
		}
		var providerID *string
		if check.SignedIn == nil || !*check.SignedIn {
			for _, provider := range providers {
				_, _, supported := providerEndpointFor(provider.providerEndpoints, agent)
				if provider.HasKey && supported && slices.Contains(provider.Agents, agent) {
					providerID = &provider.ID
					break
				}
			}
			if providerID == nil && check.SignedIn != nil && agent != "antigravity" {
				continue
			}
		}
		index = slices.IndexFunc(discoverableAgents, func(entry discoverableAgent) bool { return entry.id == agent })
		name := agent
		if index >= 0 {
			name = discoverableAgents[index].name
		}
		targets = append(targets, delegationTarget{Name: name, Agent: agent, ReadOnly: agentDelegationReadOnly(agent),
			Quota: s.agentDelegationQuota(agent, nil, providerID, now), ModelProvider: providerID})
	}
	return targets, nil
}

func (s *Server) agentDelegationQuota(agent string, model, provider *string, now int64) delegationQuota {
	if provider != nil {
		return delegationQuota{State: "provider"}
	}
	account := s.effectiveAccount(agent, nil)
	s.agentUsage.mu.RLock()
	usage, found := s.agentUsage.list[accountUsageKey(agent, account)]
	s.agentUsage.mu.RUnlock()
	if !found || usage.Status == "signed-out" {
		return delegationQuota{State: "unknown"}
	}
	quota := delegationQuota{State: "unknown", Stale: usage.Status == "error" || now-usage.UpdatedAt > (30*time.Minute).Milliseconds()}
	if len(usage.Windows) > 0 {
		quota.State = "ok"
	}
	for _, window := range usage.Windows {
		if window.Model != nil && (model == nil || !strings.Contains(strings.ToLower(*model), strings.ToLower(*window.Model))) ||
			window.ResetsAt != nil && *window.ResetsAt <= now {
			continue
		}
		if quota.Window == nil || quota.Window.UsedPercent < window.UsedPercent {
			quota.Window = &window
		}
	}
	if quota.Window != nil {
		switch {
		case quota.Window.UsedPercent >= 100:
			quota.State = "exhausted"
		case quota.Window.UsedPercent >= 80:
			quota.State = "tight"
		}
	}
	return quota
}
