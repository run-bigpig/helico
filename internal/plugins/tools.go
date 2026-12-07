package plugins

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/run-bigpig/helico-plugins/sdk/plugin"
)

var toolName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,30}[a-z0-9]$`)

func validateTools(tools []plugin.Tool, sources map[string]bool) ([]string, error) {
	if len(tools) > 32 {
		return nil, errors.New("插件声明的工具过多")
	}
	var names []string
	for _, tool := range tools {
		name := tool.FullName()
		if slices.Contains([]string{"helico", "show", "user", "terminal", "history", "browser"}, tool.Source) || !sources[tool.Source] || !toolName.MatchString(tool.Name) || strings.Contains(tool.Name, "__") ||
			strings.TrimSpace(tool.Description) == "" || len([]rune(tool.Description)) > 500 ||
			(tool.Access != "read" && tool.Access != "write") || slices.Contains(names, name) || len(name) > 64 {
			return nil, fmt.Errorf("插件工具 %q 的声明无效或重名", name)
		}
		if _, err := resolveToolSchema(tool.InputSchema); err != nil {
			return nil, fmt.Errorf("插件工具 %q 的输入 Schema 无效: %w", name, err)
		}
		names = append(names, name)
	}
	return names, nil
}

func resolveToolSchema(raw json.RawMessage) (*jsonschema.Resolved, error) {
	var schema jsonschema.Schema
	if len(raw) > 12*1024 || json.Unmarshal(raw, &schema) != nil || schema.Type != "object" {
		return nil, errors.New("expected an object schema")
	}
	return schema.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
}

func ValidateToolArguments(tool plugin.Tool, raw json.RawMessage) (json.RawMessage, error) {
	var arguments map[string]any
	if len(raw) > 64*1024 || json.Unmarshal(raw, &arguments) != nil || arguments == nil {
		return nil, errors.New("expected a JSON argument object")
	}
	schema, err := resolveToolSchema(tool.InputSchema)
	if err != nil {
		return nil, err
	}
	if err := schema.Validate(arguments); err != nil {
		return nil, err
	}
	// Preserve the original precision when sending validated numbers to the plugin.
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&arguments); err != nil {
		return nil, err
	}
	return json.Marshal(arguments)
}
