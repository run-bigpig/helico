package codex

import (
	"encoding/json"
	"slices"
)

// Model contains the display and reasoning options advertised by the App Server.
type Model struct {
	ID, Label     string
	Description   *string
	Efforts       []string
	IsDefault     bool
	DefaultEffort string
}

// Models selects the visible App Server models and applies a configured default.
func Models(raw json.RawMessage, configured string) []Model {
	var result struct{ Data []json.RawMessage }
	if json.Unmarshal(raw, &result) != nil {
		return nil
	}
	models := make([]Model, 0, len(result.Data))
	for _, entry := range result.Data {
		var model struct {
			ID, DisplayName, Description *string
			Hidden, IsDefault            bool
			SupportedReasoningEfforts    json.RawMessage
			DefaultReasoningEffort       string
		}
		if json.Unmarshal(entry, &model) != nil || model.ID == nil || model.Hidden {
			continue
		}
		label := *model.ID
		if model.DisplayName != nil {
			label = *model.DisplayName
		}
		efforts := make([]string, 0)
		var offered []struct{ ReasoningEffort *string }
		if json.Unmarshal(model.SupportedReasoningEfforts, &offered) == nil {
			for _, choice := range offered {
				if choice.ReasoningEffort == nil {
					efforts = []string{}
					break
				}
				efforts = append(efforts, *choice.ReasoningEffort)
			}
		}
		models = append(models, Model{ID: *model.ID, Label: label, Description: model.Description, Efforts: efforts,
			IsDefault: model.IsDefault, DefaultEffort: model.DefaultReasoningEffort})
	}
	if len(models) == 0 {
		return nil
	}
	if slices.ContainsFunc(models, func(model Model) bool { return model.ID == configured }) {
		for index := range models {
			models[index].IsDefault = models[index].ID == configured
		}
	}
	return models
}

// ConfigSummary retains the fields Helico needs from config/read.
type ConfigSummary struct {
	Config struct {
		Model      *string             `json:"model"`
		MCPServers map[string]struct{} `json:"mcp_servers,omitempty"`
	} `json:"config"`
}

// SummarizeConfig drops settings that are not needed by the model picker or MCP launch.
func SummarizeConfig(raw json.RawMessage) ConfigSummary {
	var result ConfigSummary
	_ = json.Unmarshal(raw, &result)
	return result
}

// ConfiguredModel reads the configured model from a config/read response.
func ConfiguredModel(raw json.RawMessage) string {
	if model := SummarizeConfig(raw).Config.Model; model != nil {
		return *model
	}
	return ""
}
