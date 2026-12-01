package core

import (
	"encoding/json"
	"net/url"
	"regexp"
	"unicode/utf16"

	"helico/internal/mcp"
)

var mcpServerName = regexp.MustCompile(mcp.ServerNamePattern)
var mcpEnvName = regexp.MustCompile(mcp.EnvNamePattern)
var mcpHeaderName = regexp.MustCompile(mcp.HeaderNamePattern)

func (issues *taskParamIssues) mcpName(raw json.RawMessage, path []any) string {
	name := issues.format(raw, path, mcpServerName, "regex")
	if name != "" && !mcp.ValidServerName(name) {
		*issues = append(*issues, taskParamIssue{Code: "custom", Path: path, Message: "Invalid input"})
	}
	return name
}

func (issues *taskParamIssues) mcpAgents(raw json.RawMessage) []string {
	agents := []string{}
	issues.array(raw, "agents", 0, 0, func(item json.RawMessage, index int) {
		agents = append(agents, issues.enum(item, []any{"agents", index}, agentKinds))
	})
	return agents
}

func parseMCPServerInput(fields map[string]json.RawMessage) (mcp.ServerInput, error) {
	var issues taskParamIssues
	var input mcp.ServerInput
	input.Name = issues.mcpName(fields["name"], []any{"name"})
	if raw := fields["previousName"]; string(raw) != "null" {
		input.PreviousName = new(issues.mcpName(raw, []any{"previousName"}))
	}
	input.Enabled = issues.boolean(fields["enabled"], []any{"enabled"})
	input.Agents = issues.mcpAgents(fields["agents"])
	raw := fields["transport"]
	transport, err := object(raw)
	if err != nil {
		issues = append(issues, unionParamIssue{Code: "invalid_type", Expected: "object", Path: []any{"transport"},
			Message: "Invalid input: expected object, received " + taskParamType(raw)})
		return input, issues.err()
	}
	_ = json.Unmarshal(transport["type"], &input.Transport.Type)
	switch input.Transport.Type {
	case "stdio":
		input.Transport.Command = derefText(issues.text(transport["command"], []any{"transport", "command"}, 1, 4096, true))
		input.Transport.Args = []string{}
		issues.arrayAt(transport["args"], []any{"transport", "args"}, 0, 64, func(item json.RawMessage, index int) {
			argument := issues.text(item, []any{"transport", "args", index}, 0, 4096, false)
			input.Transport.Args = append(input.Transport.Args, derefText(argument))
		})
		if raw := transport["cwd"]; string(raw) != "null" {
			input.Transport.Cwd = issues.text(raw, []any{"transport", "cwd"}, 0, 4096, true)
		}
		input.Transport.Env = issues.mcpSecrets(transport["env"], "env", mcpEnvName)
	case "http":
		path := []any{"transport", "url"}
		if address := issues.text(transport["url"], path, 0, 0, true); address != nil {
			parsed, err := url.Parse(*address)
			if err != nil || !parsed.IsAbs() {
				issues = append(issues, taskParamIssue{Code: "invalid_format", Format: "url", Path: path, Message: "Invalid URL"})
			}
			issues.checkLength(len(utf16.Encode([]rune(*address))), 0, 2048, "string", path)
			input.Transport.URL = *address
		}
		input.Transport.Headers = issues.mcpSecrets(transport["headers"], "headers", mcpHeaderName)
	default:
		issues = append(issues, unionParamIssue{Code: "invalid_union", Errors: []any{}, Note: "No matching discriminator",
			Discriminator: "type", Options: []string{"stdio", "http"}, Path: []any{"transport", "type"},
			Message: "Invalid discriminator value. Expected 'stdio' | 'http'"})
	}
	return input, issues.err()
}

func (issues *taskParamIssues) mcpSecrets(raw json.RawMessage, field string, pattern *regexp.Regexp) []mcp.SecretInput {
	secrets := []mcp.SecretInput{}
	issues.arrayAt(raw, []any{"transport", field}, 0, 64, func(item json.RawMessage, index int) {
		value := issues.object(item, []any{"transport", field, index})
		if value == nil {
			return
		}
		secret := mcp.SecretInput{Key: issues.format(value["key"], []any{"transport", field, index, "key"}, pattern, "regex")}
		if raw := value["value"]; string(raw) != "null" {
			secret.Value = issues.text(raw, []any{"transport", field, index, "value"}, 0, 16384, false)
		}
		secrets = append(secrets, secret)
	})
	return secrets
}

func parseMCPImport(fields map[string]json.RawMessage) ([]mcp.ImportItem, []string, error) {
	var issues taskParamIssues
	items := []mcp.ImportItem{}
	issues.array(fields["items"], "items", 1, 64, func(item json.RawMessage, index int) {
		entry := issues.object(item, []any{"items", index})
		if entry == nil {
			return
		}
		items = append(items, mcp.ImportItem{
			Source: issues.enum(entry["source"], []any{"items", index, "source"}, agentKinds),
			Name:   derefText(issues.text(entry["name"], []any{"items", index, "name"}, 0, 200, false)),
			As:     issues.mcpName(entry["as"], []any{"items", index, "as"}),
		})
	})
	agents := issues.mcpAgents(fields["agents"])
	return items, agents, issues.err()
}
