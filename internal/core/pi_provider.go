package core

import (
	"path/filepath"
	"slices"
	"strings"

	"helico/internal/privatejson"
)

const piProviderKeyEnv = "HELICO_MODEL_PROVIDER_KEY"

func piProviderEfforts(efforts []string) []string {
	levels := make([]string, 0, len(efforts))
	for _, effort := range efforts {
		if slices.Contains(piThinkingLevels, effort) {
			levels = append(levels, effort)
		}
	}
	return levels
}

func writePiProvider(dir string, route modelProviderRoute) error {
	wire, base, bearer := "openai-completions", strings.TrimRight(route.BaseURL, "/"), false
	switch route.Wire {
	case "anthropic":
		wire, base = "anthropic-messages", anthropicProviderBase(route.BaseURL)
		bearer = route.Anthropic != nil && route.Anthropic.Auth == "auth_token"
	case "openai-responses":
		wire = "openai-responses"
	}
	headers := make(map[string]string, len(route.Headers))
	for name, value := range route.Headers {
		// Pi interprets dollar references and leading exclamation marks in its
		// config. helico provider settings supply literal HTTP header values.
		value = strings.ReplaceAll(value, "$", "$$")
		if strings.HasPrefix(value, "!") {
			value = "$" + value
		}
		headers[name] = value
	}
	models := make([]map[string]any, 0, len(route.Models))
	for _, model := range route.Models {
		label, contextWindow, output := model.ID, 128_000, 16_384
		if model.Label != nil {
			label = *model.Label
		}
		if model.ContextWindow != nil {
			contextWindow = *model.ContextWindow
		}
		if model.MaxOutput != nil {
			output = *model.MaxOutput
		}
		input := []string{"text"}
		if isTrue(model.Images) {
			input = append(input, "image")
		}
		levels := piProviderEfforts(model.Efforts)
		entry := map[string]any{"id": model.ID, "name": label, "contextWindow": contextWindow,
			"maxTokens": output, "input": input, "reasoning": len(levels) > 0}
		if len(levels) > 0 {
			mapping := make(map[string]*string, len(piThinkingLevels))
			for _, level := range piThinkingLevels {
				mapping[level] = nil
				if slices.Contains(levels, level) {
					mapping[level] = new(level)
				}
			}
			entry["thinkingLevelMap"] = mapping
		}
		models = append(models, entry)
	}
	return privatejson.Write(filepath.Join(dir, "models.json"), map[string]any{
		"providers": map[string]any{"helico-" + route.ProviderID: map[string]any{
			"name": route.Name, "baseUrl": base, "api": wire, "apiKey": "$" + piProviderKeyEnv,
			"authHeader": bearer, "headers": headers, "models": models,
		}},
	})
}
