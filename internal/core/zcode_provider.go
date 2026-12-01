package core

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"helico/internal/privatejson"
	"helico/internal/store"
)

func (provider modelProviderLaunch) zcodeConfig() map[string]any {
	route := provider.route
	id := "helico-" + route.ProviderID
	api, base := "openai-chat-completions", strings.TrimRight(route.BaseURL, "/")
	effort := `{"reasoning_effort": reasoningLevel}`
	switch route.Wire {
	case "anthropic":
		api = "anthropic-messages"
		base = anthropicProviderBase(base)
	case "openai-responses":
		api, effort = "openai-responses", `{"reasoning": {"effort": reasoningLevel}}`
	}
	headers := make(map[string]string, len(route.Headers))
	for name, value := range route.Headers {
		headers[name] = value
	}
	models := make([]string, 0, len(route.Models))
	rules := make([]map[string]any, 0, len(route.Models))
	for _, model := range route.Models {
		models = append(models, model.ID)
		properties, options := map[string]any{}, map[string]any{}
		if model.ContextWindow != nil {
			properties["contextWindow"] = *model.ContextWindow
		}
		if isTrue(model.Images) {
			properties["inputFormat"] = map[string]bool{"supportsImage": true}
		}
		if model.MaxOutput != nil {
			options["maxOutputTokens"] = map[string]int{"max": *model.MaxOutput}
		}
		if len(model.Efforts) != 0 && route.Wire != "anthropic" {
			options["reasoningLevel"] = map[string]any{
				"values": model.Efforts, "map": `reasoningLevel == "disabled" ? {} : ` + effort,
			}
		}
		config := map[string]any{"enabled": true, "optionSpecs": options}
		if len(properties) != 0 {
			config["properties"] = properties
		}
		rules = append(rules, map[string]any{"providerId": id, "modelId": model.ID, "config": config})
	}
	return map[string]any{"schemaVersion": 1, "config": map[string]any{
		"providerConfigRules": map[string]any{"providerRules": []map[string]any{{
			"providerId": id, "providerName": route.ProviderID, "enabled": true,
			"config": map[string]any{
				"group": "standard-personal", "access": map[string]string{"type": "api-key", "apiKey": provider.apiKey},
				"api":              map[string]any{"type": api, "baseUrl": base, "headers": headers},
				"personalModelIds": models, "modelOrder": models, "visibility": "visible",
			},
		}}},
		"modelConfigRules":      map[string]any{"providerModelRules": rules, "manualProviderModelRules": []any{}},
		"providerOrder":         []string{id},
		"defaultModelSelection": map[string]string{"providerId": id, "modelId": route.DefaultModel},
	}}
}

func (s *Server) prepareZCodeProvider(launch store.ChatLaunch, provider modelProviderLaunch) (map[string]string, error) {
	dir := filepath.Join(s.dataHome, "sessions", launch.ConversationID, "launch", launch.StageID)
	v2 := filepath.Join(dir, ".zcode", "v2")
	if err := os.MkdirAll(v2, 0700); err != nil {
		return nil, err
	}
	file := filepath.Join(v2, "provider_config.json")
	if err := privatejson.Write(file, provider.zcodeConfig()); err != nil {
		return nil, err
	}
	return map[string]string{
		"ZCODE_DATA_BASE_DIR":                 dir,
		"ZCODE_PERSONAL_PROVIDER_CONFIG_FILE": file,
		"ZCODE_CLI_CREDENTIALS_FILE":          filepath.Join(v2, "credentials.json"),
		"HELICO_MODEL_PROVIDER":               provider.route.ProviderID,
	}, nil
}

func (s *Server) removeZCodeProvider(conversationID, stageID string) {
	if len(conversationID) != 36 || uuid.Validate(conversationID) != nil || len(stageID) != 36 || uuid.Validate(stageID) != nil {
		return
	}
	root, err := os.OpenRoot(filepath.Join(s.dataHome, "sessions"))
	if err == nil {
		defer root.Close()
		err = root.RemoveAll(filepath.Join(conversationID, "launch", stageID))
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("Clean ZCode provider files for stage %s: %v", stageID, err)
	}
}
