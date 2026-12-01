package core

import (
	"encoding/json"
	"slices"
	"strings"
)

var modelProviderPresetIDs = []string{
	"volcengine-agent-plan", "volcengine-coding-plan", "zhipu-glm-coding", "zai-glm-coding", "kimi-code",
	"minimax-cn", "minimax", "bailian-token-plan", "deepseek",
}

var providerClaudeEnvironment = []string{
	"API_TIMEOUT_MS", "ENABLE_TOOL_SEARCH", "CLAUDE_CODE_MAX_OUTPUT_TOKENS", "CLAUDE_CODE_AUTO_COMPACT_WINDOW",
}

func parseModelProviderInput(fields map[string]json.RawMessage, saving bool) (modelProviderInput, error) {
	var issues taskParamIssues
	var input modelProviderInput
	if raw := fields["id"]; string(raw) != "null" {
		input.ID = new(issues.format(raw, []any{"id"}, catalogProviderID, "regex"))
	}
	if saving {
		input.Name = derefText(issues.text(fields["name"], []any{"name"}, 1, 60, true))
	}
	input.Preset = issues.providerPreset(fields["preset"])
	input.providerEndpoints = issues.providerEndpoints(fields)
	if saving {
		input.Models = []providerModel{}
		issues.array(fields["models"], "models", 1, 100, func(raw json.RawMessage, index int) {
			input.Models = append(input.Models, issues.providerModel(raw, index))
		})
		input.DefaultModel = derefText(issues.text(fields["defaultModel"], []any{"defaultModel"}, 1, 0, true))
		input.SmallModel = derefText(issues.text(fields["smallModel"], []any{"smallModel"}, 1, 0, true))
		input.Agents = []string{}
		issues.array(fields["agents"], "agents", 0, 0, func(raw json.RawMessage, index int) {
			input.Agents = append(input.Agents, issues.enum(raw, []any{"agents", index}, agentKinds))
		})
	}
	if raw := fields["apiKey"]; string(raw) != "null" {
		input.APIKey = issues.text(raw, []any{"apiKey"}, 1, 4096, true)
		if input.APIKey != nil && strings.ContainsAny(*input.APIKey, "\r\n\x00") {
			issues.providerRefinement([]any{"apiKey"})
		}
	}
	if raw := fields["headers"]; len(raw) != 0 {
		input.Headers = issues.providerHeaders(raw)
	}
	if raw := fields["smallJobs"]; saving && len(raw) != 0 {
		input.SmallJobs = new(issues.enum(raw, []any{"smallJobs"}, []string{"provider", "account", "off"}))
	}
	return input, issues.err()
}

func (issues *taskParamIssues) providerPreset(raw json.RawMessage) string {
	var preset string
	if json.Unmarshal(raw, &preset) == nil && (preset == "custom" || slices.Contains(modelProviderPresetIDs, preset)) {
		return preset
	}
	var presetErrors taskParamIssues
	presetErrors.enum(raw, []any{}, modelProviderPresetIDs)
	literalErrors := taskParamIssues{taskParamIssue{Code: "invalid_value", Values: []string{"custom"}, Path: []any{},
		Message: `Invalid input: expected "custom"`}}
	*issues = append(*issues, struct {
		Code    string            `json:"code"`
		Errors  []taskParamIssues `json:"errors"`
		Path    []any             `json:"path"`
		Message string            `json:"message"`
	}{"invalid_union", []taskParamIssues{presetErrors, literalErrors}, []any{"preset"}, "Invalid input"})
	return ""
}

func (issues *taskParamIssues) providerRefinement(path []any) {
	*issues = append(*issues, taskParamIssue{Code: "custom", Path: path, Message: "Invalid input"})
}

func (issues *taskParamIssues) providerEndpoints(fields map[string]json.RawMessage) providerEndpoints {
	var endpoints providerEndpoints
	if raw := fields["anthropic"]; len(raw) != 0 && string(raw) != "null" {
		options := issues.object(raw, []any{"anthropic"})
		if options != nil {
			endpoint := &providerAnthropic{
				BaseURL: derefText(issues.providerURL(options["baseUrl"], []any{"anthropic", "baseUrl"})),
				Auth:    issues.enum(options["auth"], []any{"anthropic", "auth"}, []string{"auth_token", "api_key"}),
				Env:     map[string]string{},
			}
			if values := issues.object(options["env"], []any{"anthropic", "env"}); values != nil {
				for _, name := range providerClaudeEnvironment {
					if value, ok := values[name]; ok {
						if parsed := issues.text(value, []any{"anthropic", "env", name}, 0, 200, false); parsed != nil {
							endpoint.Env[name] = *parsed
						}
						delete(values, name)
					}
				}
				if len(values) != 0 {
					issues.providerRefinement([]any{"anthropic", "env"})
				}
			}
			endpoints.Anthropic = endpoint
		}
	}
	if raw := fields["openai"]; len(raw) != 0 && string(raw) != "null" {
		options := issues.object(raw, []any{"openai"})
		if options != nil {
			endpoint := &providerOpenAI{
				ChatURL:      issues.nullableProviderURL(options["chatUrl"], []any{"openai", "chatUrl"}),
				ResponsesURL: issues.nullableProviderURL(options["responsesUrl"], []any{"openai", "responsesUrl"}),
			}
			if providerURLUnset(options["chatUrl"]) && providerURLUnset(options["responsesUrl"]) {
				issues.providerRefinement([]any{"openai"})
			}
			endpoints.OpenAI = endpoint
		}
	}
	return endpoints
}

func (issues *taskParamIssues) nullableProviderURL(raw json.RawMessage, path []any) *string {
	// Earlier Go clients omitted the unused address.
	if providerURLUnset(raw) {
		return nil
	}
	return issues.providerURL(raw, path)
}

func providerURLUnset(raw json.RawMessage) bool { return len(raw) == 0 || string(raw) == "null" }

func (issues *taskParamIssues) providerURL(raw json.RawMessage, path []any) *string {
	address := issues.text(raw, path, 0, 2048, true)
	if address != nil && providerAddressProblem(*address) != "" {
		issues.providerRefinement(path)
	}
	return address
}

func (issues *taskParamIssues) providerModel(raw json.RawMessage, index int) providerModel {
	var model providerModel
	fields := issues.object(raw, []any{"models", index})
	if fields == nil {
		return model
	}
	model.ID = derefText(issues.text(fields["id"], []any{"models", index, "id"}, 1, 200, true))
	if value := fields["label"]; len(value) != 0 && string(value) != "null" {
		model.Label = issues.text(value, []any{"models", index, "label"}, 0, 200, true)
	}
	if value := fields["contextWindow"]; len(value) != 0 && string(value) != "null" {
		model.ContextWindow = new(int(issues.boundedInteger(value, []any{"models", index, "contextWindow"}, 0, 0, false)))
	}
	if value := fields["maxOutput"]; len(value) != 0 && string(value) != "null" {
		model.MaxOutput = new(int(issues.boundedInteger(value, []any{"models", index, "maxOutput"}, 0, 0, false)))
	}
	model.Efforts = []string{}
	issues.arrayAt(fields["efforts"], []any{"models", index, "efforts"}, 0, 10, func(raw json.RawMessage, effort int) {
		if value := issues.text(raw, []any{"models", index, "efforts", effort}, 1, 40, false); value != nil {
			model.Efforts = append(model.Efforts, *value)
		}
	})
	if value := fields["reasoningSummaries"]; len(value) != 0 {
		model.ReasoningSummaries = issues.boolean(value, []any{"models", index, "reasoningSummaries"})
	}
	if value := fields["images"]; len(value) != 0 {
		model.Images = issues.boolean(value, []any{"models", index, "images"})
	}
	return model
}

func (issues *taskParamIssues) providerHeaders(raw json.RawMessage) map[string]string {
	fields, err := object(raw)
	if err != nil {
		issues.wrongType(raw, "record", []any{"headers"})
		return nil
	}
	headers := make(map[string]string, len(fields))
	for name, value := range fields {
		if content := issues.text(value, []any{"headers", name}, 0, 0, false); content != nil {
			headers[name] = *content
		}
	}
	if len(headers) == len(fields) && !validProviderHeaders(headers) {
		issues.providerRefinement([]any{"headers"})
	}
	return headers
}
