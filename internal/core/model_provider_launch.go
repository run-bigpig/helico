package core

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"

	"helico/internal/protocol"
	"helico/internal/store"
)

type modelProviderRoute struct {
	ProviderID   string             `json:"providerId"`
	Name         string             `json:"name"`
	Wire         string             `json:"wire"`
	BaseURL      string             `json:"baseUrl"`
	Anthropic    *providerAnthropic `json:"anthropic"`
	Key          string             `json:"key"`
	Models       []providerModel    `json:"models"`
	DefaultModel string             `json:"defaultModel"`
	SmallModel   string             `json:"smallModel"`
	Headers      map[string]string  `json:"headers"`
	SmallJobs    string             `json:"smallJobs"`
}

type modelProviderLaunch struct {
	route  modelProviderRoute
	apiKey string
}

func (s *Server) modelProviderForStage(ctx context.Context, id *string, conversationID, agent string, required bool) (*modelProviderLaunch, *store.ConversationRoute, error) {
	if id == nil {
		return nil, nil, nil
	}
	if !catalogProviderID.MatchString(*id) {
		return nil, nil, invalid("invalid model provider id")
	}
	view := &store.ConversationRoute{ProviderID: *id, Reason: "unavailable"}
	var previous *store.ConversationStage
	if conversationID != "" {
		stages, err := s.db.Stages(ctx, conversationID)
		if err != nil {
			return nil, view, err
		}
		for index := len(stages) - 1; index >= 0; index-- {
			if stages[index].Agent == agent {
				previous = &stages[index]
				break
			}
		}
	}
	provider, key, err := s.resolveModelProvider(*id)
	view.Name = optionalText(provider.Name)
	if previous != nil && string(previous.ProviderRoute) == "null" && !required {
		conversation, err := s.db.Conversation(ctx, conversationID)
		if err != nil {
			return nil, view, err
		}
		if conversation.AuthenticationAgent != agent || !sameText(conversation.ModelProvider, id) {
			view.Reason = "agent-unsupported"
			return nil, view, nil
		}
	}
	if err != nil || key == "" {
		if previous != nil && view.Name == nil {
			var route modelProviderRoute
			if json.Unmarshal(previous.ProviderRoute, &route) == nil {
				view.Name = optionalText(route.Name)
			}
		}
		return nil, view, protocol.Reject("model-provider-unavailable", "这个会话的服务商已删除或没有 API Key，请在设置里补上后重试")
	}
	wire, address, found := providerEndpointFor(provider.providerEndpoints, agent)
	if !found || !slices.Contains(provider.Agents, agent) {
		if required || previous != nil {
			return nil, view, protocol.Reject("model-provider-unavailable", "服务商「"+provider.Name+"」不服务这个 Agent")
		}
		view.Reason = "agent-unsupported"
		return nil, view, nil
	}
	view.Reason = "served"
	route := modelProviderRoute{ProviderID: *id, Name: provider.Name, Wire: wire, BaseURL: address,
		Key: *id + "|" + wire + "|" + address, Models: provider.Models, DefaultModel: *provider.DefaultModel,
		SmallModel: *provider.SmallModel, Headers: provider.Headers, SmallJobs: provider.SmallJobs}
	if wire == "anthropic" {
		route.Anthropic = provider.Anthropic
	}
	return &modelProviderLaunch{route: route, apiKey: key}, view, nil
}

func sameModelProviderRoute(previous json.RawMessage, provider *modelProviderLaunch) bool {
	var route *modelProviderRoute
	if len(previous) != 0 && json.Unmarshal(previous, &route) != nil {
		return false
	}
	return route == nil && provider == nil || route != nil && provider != nil && route.Key == provider.route.Key
}

func providerModelID(agent string, model providerModel) string {
	if agent == "claude" && model.ContextWindow != nil && *model.ContextWindow >= 1000000 {
		return model.ID + "[1m]"
	}
	return model.ID
}

func (route modelProviderRoute) catalog(agent string) []chatModel {
	models := make([]chatModel, 0, len(route.Models))
	for _, model := range route.Models {
		label := model.ID
		if model.Label != nil {
			label = *model.Label
		}
		id := providerModelID(agent, model)
		efforts := model.Efforts
		switch agent {
		case "opencode", "pi", "zcode":
			id = "helico-" + route.ProviderID + "/" + id
			if agent == "pi" {
				efforts = piProviderEfforts(efforts)
			}
		case "dsh":
			id = dshProviderModelID(route.ProviderID, id)
			efforts = make([]string, 0, len(model.Efforts))
			for _, effort := range model.Efforts {
				if slices.Contains([]string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}, effort) {
					efforts = append(efforts, effort)
				}
			}
		}
		models = append(models, chatModel{ID: id, Label: label, Efforts: efforts,
			IsDefault: model.ID == route.DefaultModel, AutoMode: agent == "zcode"})
	}
	return models
}

func modelProviderCatalog(agent string, raw json.RawMessage) []chatModel {
	var route *modelProviderRoute
	if json.Unmarshal(raw, &route) != nil || route == nil {
		return nil
	}
	return route.catalog(agent)
}

func (provider modelProviderLaunch) validateOptions(agent string, model, effort *string) error {
	models := provider.route.catalog(agent)
	state := chatItem{"models": models}
	selected := provider.route.defaultFor(agent)
	if model != nil {
		selected = *model
		if err := validateChatOption(state, selected, "model", selected, false); err != nil {
			return err
		}
	}
	if effort != nil {
		return validateChatOption(state, selected, "effort", *effort, false)
	}
	return nil
}

func (route modelProviderRoute) defaultFor(agent string) string {
	switch agent {
	case "opencode", "pi", "zcode":
		return "helico-" + route.ProviderID + "/" + route.DefaultModel
	case "dsh":
		return dshProviderModelID(route.ProviderID, route.DefaultModel)
	}
	for _, model := range route.Models {
		if model.ID == route.DefaultModel {
			return providerModelID(agent, model)
		}
	}
	return route.DefaultModel
}

func dshProviderModelID(provider, model string) string {
	return string(encodeJSON([]string{"helico-" + provider, model}))
}

func (provider modelProviderLaunch) codexOverrides(model string) ([]string, map[string]string) {
	route := provider.route
	const keyName = "HELICO_MODEL_PROVIDER_KEY"
	name := "helico-" + route.ProviderID
	entry := []string{"name=" + string(encodeJSON(name)), "base_url=" + string(encodeJSON(route.BaseURL)),
		`env_key="` + keyName + `"`, `wire_api="responses"`, "requires_openai_auth=false"}
	if len(route.Headers) > 0 {
		var headers []string
		for _, key := range slices.Sorted(maps.Keys(route.Headers)) {
			headers = append(headers, string(encodeJSON(key))+"="+string(encodeJSON(route.Headers[key])))
		}
		entry = append(entry, "http_headers={"+strings.Join(headers, ",")+"}")
	}
	args := []string{"-c", "model_provider=" + string(encodeJSON(name)), "-c", "model_providers." + name + "={" + strings.Join(entry, ",") + "}",
		"-c", "model=" + string(encodeJSON(model)), "-c", `shell_environment_policy.set.` + keyName + `=""`}
	for _, chosen := range route.Models {
		if chosen.ID == model {
			if chosen.ContextWindow != nil {
				args = append(args, "-c", "model_context_window="+strconv.Itoa(*chosen.ContextWindow))
			}
			if chosen.ReasoningSummaries != nil && !*chosen.ReasoningSummaries {
				args = append(args, "-c", `model_reasoning_summary="none"`)
			}
			break
		}
	}
	return args, map[string]string{keyName: provider.apiKey, "HELICO_MODEL_PROVIDER": route.ProviderID}
}

func (provider modelProviderLaunch) claudeEnvironment() map[string]string {
	route := provider.route
	env := make(map[string]string)
	for _, name := range []string{"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY",
		"CLAUDE_CODE_USE_ANTHROPIC_AWS", "CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD", "CLAUDE_CODE_USE_GATEWAY",
		"CLAUDE_CODE_USE_MANTLE", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_CUSTOM_HEADERS", "ANTHROPIC_MODEL",
		"ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY"} {
		env[name] = ""
	}
	maps.Copy(env, route.Anthropic.Env)
	if route.Anthropic.Auth == "api_key" {
		env["ANTHROPIC_API_KEY"] = provider.apiKey
	} else {
		env["ANTHROPIC_AUTH_TOKEN"] = provider.apiKey
	}
	env["CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST"] = "1"
	env["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] = "1"
	env["ANTHROPIC_BASE_URL"] = anthropicProviderBase(route.BaseURL)
	env["HELICO_MODEL_PROVIDER"] = route.ProviderID
	var headers []string
	for _, name := range slices.Sorted(maps.Keys(route.Headers)) {
		headers = append(headers, name+": "+route.Headers[name])
	}
	env["ANTHROPIC_CUSTOM_HEADERS"] = strings.Join(headers, "\n")
	defaultModel, smallModel := route.defaultFor("claude"), route.SmallModel
	var window int
	for _, model := range route.Models {
		if model.ID == route.SmallModel {
			smallModel = providerModelID("claude", model)
		}
		if model.ContextWindow != nil && *model.ContextWindow < 1000000 && (window == 0 || *model.ContextWindow < window) {
			window = *model.ContextWindow
		}
	}
	if window > 0 {
		env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"] = strconv.Itoa(window)
	}
	env["ANTHROPIC_DEFAULT_OPUS_MODEL"], env["ANTHROPIC_DEFAULT_SONNET_MODEL"] = defaultModel, defaultModel
	env["ANTHROPIC_DEFAULT_HAIKU_MODEL"], env["ANTHROPIC_SMALL_FAST_MODEL"] = smallModel, smallModel
	return env
}
