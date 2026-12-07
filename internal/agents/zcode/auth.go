package zcode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"helico/internal/agents/cli"
)

type modelRule struct {
	ProviderID, ModelID string
	Config              struct{ Enabled *bool }
}

func AuthStatus(home string) cli.AuthStatus {
	dir := filepath.Join(home, ".zcode", "v2")
	providers := strings.TrimSpace(os.Getenv("ZCODE_PERSONAL_PROVIDER_CONFIG_FILE"))
	if providers == "" {
		providers = filepath.Join(dir, "provider_config.json")
	}
	var personal struct {
		Config struct {
			DefaultModelSelection struct{ ProviderID, ModelID string }
			ModelConfigRules      struct {
				ProviderModelRules, ManualProviderModelRules []modelRule
			}
			ProviderConfigRules struct {
				ProviderRules []struct {
					ProviderID string
					Enabled    *bool
					Config     struct {
						Access struct{ Type, APIKey string }
					}
				}
			}
		}
	}
	if json.Unmarshal(cli.ReadAuthFile(providers), &personal) == nil {
		selected := personal.Config.DefaultModelSelection
		disabled := func(rule modelRule) bool {
			return rule.ProviderID == selected.ProviderID && rule.ModelID == selected.ModelID &&
				rule.Config.Enabled != nil && !*rule.Config.Enabled
		}
		rules := personal.Config.ModelConfigRules
		if selected.ProviderID == "" || selected.ModelID == "" ||
			slices.ContainsFunc(rules.ProviderModelRules, disabled) || slices.ContainsFunc(rules.ManualProviderModelRules, disabled) {
			return cli.AuthStatus{}
		}
		for _, provider := range personal.Config.ProviderConfigRules.ProviderRules {
			if provider.ProviderID != selected.ProviderID || provider.Enabled != nil && !*provider.Enabled {
				continue
			}
			access := provider.Config.Access
			if access.Type == "api-key" || access.Type == "zhipu-coding-plan-api-key" {
				if strings.TrimSpace(access.APIKey) != "" {
					return cli.AuthStatus{Mode: cli.APIKey}
				}
				return cli.AuthStatus{Mode: cli.ExternalProviderIncomplete}
			}
		}
	}
	return cli.AuthStatus{}
}
