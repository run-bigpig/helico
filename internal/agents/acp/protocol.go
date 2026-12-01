package acp

import (
	"encoding/json"
	"errors"
	"slices"
)

const Version = 1

type Capabilities struct {
	OpenExisting string
	Directories  bool
	Images       bool
	Fork         bool
	AuthMethods  []string
}

func Initialize(version string) map[string]any {
	return map[string]any{
		"protocolVersion": Version,
		"clientInfo":      map[string]string{"name": "helico", "version": version},
		"clientCapabilities": map[string]any{
			"fs":       map[string]bool{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
	}
}

func ReadCapabilities(data json.RawMessage) (Capabilities, error) {
	var reply struct {
		ProtocolVersion   json.RawMessage
		AuthMethods       []struct{ ID string }
		AgentCapabilities struct {
			LoadSession         bool
			PromptCapabilities  struct{ Image bool }
			SessionCapabilities struct {
				AdditionalDirectories, Fork, Resume json.RawMessage
			}
		}
	}
	if json.Unmarshal(data, &reply) != nil ||
		string(reply.ProtocolVersion) != "1" && string(reply.ProtocolVersion) != `"1"` {
		return Capabilities{}, errors.New("unsupported ACP protocol version")
	}
	reported := reply.AgentCapabilities
	capabilities := Capabilities{
		Directories: enabled(reported.SessionCapabilities.AdditionalDirectories),
		Fork:        enabled(reported.SessionCapabilities.Fork),
		Images:      reported.PromptCapabilities.Image,
	}
	if reported.LoadSession {
		capabilities.OpenExisting = "session/load"
	} else if enabled(reported.SessionCapabilities.Resume) {
		capabilities.OpenExisting = "session/resume"
	}
	for _, method := range reply.AuthMethods {
		if method.ID != "" {
			capabilities.AuthMethods = append(capabilities.AuthMethods, method.ID)
		}
	}
	return capabilities, nil
}

func enabled(raw json.RawMessage) bool {
	return string(raw) == "true" || len(raw) > 0 && raw[0] == '{'
}

type MCPServer struct {
	Name    string      `json:"name"`
	Command string      `json:"command"`
	Args    []string    `json:"args"`
	Env     []MCPEnvVar `json:"env"`
}

type MCPEnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type SessionParams struct {
	CWD                   string      `json:"cwd"`
	SessionID             string      `json:"sessionId,omitempty"`
	AdditionalDirectories []string    `json:"additionalDirectories,omitempty"`
	MCPServers            []MCPServer `json:"mcpServers"`
}

type Value struct {
	Value         string
	Name          string
	Description   *string
	ContextWindow *int
	CostRate      *string
}

type Config struct {
	ID, Category, Name, CurrentValue string
	Values                           []Value
	Legacy                           bool
}

type Session struct {
	ID         string
	Config     []Config
	ConfigSent bool
}

func ReadSession(data json.RawMessage) (Session, error) {
	var reply struct {
		SessionID     string
		ConfigOptions json.RawMessage
		Modes         *struct {
			CurrentModeID  string
			AvailableModes []struct {
				ID, Name    string
				Description *string
			}
		}
		Models *struct {
			CurrentModelID  string
			AvailableModels []struct {
				ModelID, Name         string
				Description, CostRate *string
				ContextWindow         *int
			}
		}
	}
	if json.Unmarshal(data, &reply) != nil {
		return Session{}, errors.New("invalid ACP session information")
	}
	session := Session{ID: reply.SessionID, Config: ReadConfig(reply.ConfigOptions),
		ConfigSent: len(reply.ConfigOptions) > 0 || reply.Modes != nil || reply.Models != nil}
	if reply.Modes != nil && !hasCategory(session.Config, "mode") {
		values := make([]Value, 0, len(reply.Modes.AvailableModes))
		for _, mode := range reply.Modes.AvailableModes {
			if mode.ID != "" {
				values = append(values, Value{Value: mode.ID, Name: mode.Name, Description: mode.Description})
			}
		}
		session.Config = append(session.Config, Config{ID: "mode", Category: "mode", Name: "Mode",
			CurrentValue: reply.Modes.CurrentModeID, Values: values, Legacy: true})
	}
	if reply.Models != nil && !hasCategory(session.Config, "model") {
		values := make([]Value, 0, len(reply.Models.AvailableModels))
		for _, model := range reply.Models.AvailableModels {
			if model.ModelID != "" {
				values = append(values, Value{Value: model.ModelID, Name: model.Name, Description: model.Description,
					ContextWindow: model.ContextWindow, CostRate: model.CostRate})
			}
		}
		session.Config = append(session.Config, Config{ID: "model", Category: "model", Name: "Model",
			CurrentValue: reply.Models.CurrentModelID, Values: values, Legacy: true})
	}
	return session, nil
}

func ReadConfig(data json.RawMessage) []Config {
	var entries []json.RawMessage
	if json.Unmarshal(data, &entries) != nil {
		return nil
	}
	config := make([]Config, 0, len(entries))
	for _, entry := range entries {
		var raw struct {
			ID, Category, Name string
			CurrentValue       *string
			Options            []json.RawMessage
		}
		if json.Unmarshal(entry, &raw) != nil || raw.ID == "" || raw.CurrentValue == nil {
			continue
		}
		option := Config{ID: raw.ID, Category: raw.Category, Name: raw.Name, CurrentValue: *raw.CurrentValue}
		for _, offered := range raw.Options {
			var entry struct {
				Value
				Options []Value
			}
			if json.Unmarshal(offered, &entry) != nil {
				continue
			}
			if entry.Value.Value != "" {
				option.Values = append(option.Values, entry.Value)
			} else {
				for _, candidate := range entry.Options {
					if candidate.Value != "" {
						option.Values = append(option.Values, candidate)
					}
				}
			}
		}
		config = append(config, option)
	}
	return config
}

func hasCategory(config []Config, category string) bool {
	return slices.ContainsFunc(config, func(option Config) bool { return option.Category == category })
}
