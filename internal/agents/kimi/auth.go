package kimi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"helico/internal/agents/cli"
)

func Home(userHome string) string {
	if dir := os.Getenv("KIMI_CODE_HOME"); dir != "" {
		return dir
	}
	return filepath.Join(userHome, ".kimi-code")
}

func AuthStatus(home string) cli.AuthStatus {
	if strings.TrimSpace(os.Getenv("KIMI_MODEL_NAME")) != "" {
		if strings.TrimSpace(os.Getenv("KIMI_MODEL_API_KEY")) != "" {
			return cli.AuthStatus{Mode: cli.APIKey}
		}
		return cli.AuthStatus{Mode: cli.ExternalProviderIncomplete}
	}
	dir := Home(home)
	var config struct {
		DefaultModel string `toml:"default_model"`
		Models       map[string]struct{ Provider string }
		Providers    map[string]struct {
			Type      string
			APIKey    string `toml:"api_key"`
			APIKeyEnv string `toml:"api_key_env"`
			Env       map[string]string
			OAuth     *struct{ Storage, Key string }
		}
	}
	raw := cli.ReadAuthFile(filepath.Join(dir, "config.toml"))
	if raw == nil || toml.Unmarshal(raw, &config) != nil {
		return cli.AuthStatus{}
	}
	selected := config.DefaultModel
	model := config.Models[selected]
	if selected == "" && len(config.Models) == 1 {
		for _, single := range config.Models {
			model = single
		}
	}
	provider, found := config.Providers[model.Provider]
	if !found {
		return cli.AuthStatus{}
	}
	if provider.APIKeyEnv != "" {
		if strings.TrimSpace(os.Getenv(provider.APIKeyEnv)) != "" {
			return cli.AuthStatus{Mode: cli.APIKey}
		}
		return cli.AuthStatus{Mode: cli.ExternalProviderIncomplete}
	}
	if provider.OAuth != nil {
		key := strings.TrimPrefix(provider.OAuth.Key, "oauth/")
		if provider.OAuth.Storage == "file" && filepath.IsLocal(key) && filepath.Base(key) == key && !strings.HasPrefix(key, ".") {
			var token struct {
				Access  string `json:"access_token"`
				Refresh string `json:"refresh_token"`
			}
			if json.Unmarshal(cli.ReadAuthFile(filepath.Join(dir, "credentials", key+".json")), &token) == nil &&
				(token.Access != "" || token.Refresh != "") {
				return cli.AuthStatus{SignedIn: new(true)}
			}
		}
		return cli.AuthStatus{}
	}
	envNames := map[string]string{
		"kimi": "KIMI_API_KEY", "anthropic": "ANTHROPIC_API_KEY", "openai": "OPENAI_API_KEY",
		"openai_responses": "OPENAI_API_KEY", "google-genai": "GOOGLE_API_KEY", "vertexai": "GOOGLE_API_KEY",
		"bedrock": "AWS_BEARER_TOKEN_BEDROCK",
	}
	if strings.TrimSpace(provider.APIKey) != "" || strings.TrimSpace(provider.Env[envNames[provider.Type]]) != "" {
		return cli.AuthStatus{Mode: cli.APIKey}
	}
	return cli.AuthStatus{}
}
