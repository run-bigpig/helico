package pi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"helico/internal/agents/cli"
)

// Names supported by Pi's built-in provider catalog. Custom bindings are read
// from models.json. A key only establishes local configuration.
var apiKeyVariables = []string{
	"ANTHROPIC_API_KEY", "ANT_LING_API_KEY", "OPENAI_API_KEY", "DEEPSEEK_API_KEY",
	"NVIDIA_API_KEY", "GEMINI_API_KEY", "MISTRAL_API_KEY", "GROQ_API_KEY",
	"CEREBRAS_API_KEY", "XAI_API_KEY", "OPENROUTER_API_KEY", "AI_GATEWAY_API_KEY",
	"ZAI_API_KEY", "ZAI_CODING_CN_API_KEY", "OPENCODE_API_KEY", "RADIUS_API_KEY",
	"TYPESAFE_API_KEY", "FIREWORKS_API_KEY", "TOGETHER_API_KEY", "BASETEN_API_KEY",
	"KIMI_API_KEY", "META_API_KEY", "MINIMAX_API_KEY", "MINIMAX_CN_API_KEY",
	"MOONSHOT_API_KEY", "QWEN_TOKEN_PLAN_TEAM_API_KEY", "QWEN_TOKEN_PLAN_TEAM_CN_API_KEY",
	"QWEN_TOKEN_PLAN_INDIVIDUAL_API_KEY", "QWEN_TOKEN_PLAN_INDIVIDUAL_CN_API_KEY",
	"XIAOMI_API_KEY", "XIAOMI_TOKEN_PLAN_CN_API_KEY", "XIAOMI_TOKEN_PLAN_AMS_API_KEY",
	"XIAOMI_TOKEN_PLAN_SGP_API_KEY",
}

func AuthStatus(home string) cli.AuthStatus {
	dir := os.Getenv("PI_CODING_AGENT_DIR")
	if dir == "" {
		dir = filepath.Join(home, ".pi", "agent")
	}
	var saved map[string]struct {
		Type, Key, Access, Refresh string
		Expires                    *float64
	}
	var models struct {
		Providers map[string]struct{ APIKey string }
	}
	if json.Unmarshal(cli.ReadAuthFile(filepath.Join(dir, "auth.json")), &saved) != nil {
		saved = nil
	}
	_ = json.Unmarshal(cli.ReadAuthFile(filepath.Join(dir, "models.json")), &models)
	hasAccount, hasKey, hasHelper := false, false, false
	for _, entry := range saved {
		switch entry.Type {
		case "oauth":
			if strings.TrimSpace(entry.Access) != "" && strings.TrimSpace(entry.Refresh) != "" && entry.Expires != nil {
				hasAccount = true
			}
		case "api_key":
			hasKey = hasKey || configuredKey(entry.Key)
			hasHelper = hasHelper || strings.HasPrefix(entry.Key, "!") && len(entry.Key) > 1
		}
	}
	for _, provider := range models.Providers {
		hasKey = hasKey || configuredKey(provider.APIKey)
		hasHelper = hasHelper || strings.HasPrefix(provider.APIKey, "!") && len(provider.APIKey) > 1
	}
	for _, variable := range apiKeyVariables {
		if strings.TrimSpace(os.Getenv(variable)) != "" {
			hasKey = true
			break
		}
	}
	switch {
	case hasHelper || hasAccount && hasKey:
		return cli.AuthStatus{Mode: cli.ExternalProvider}
	case hasKey:
		return cli.AuthStatus{Mode: cli.APIKey}
	case hasAccount:
		return cli.AuthStatus{SignedIn: new(true)}
	default:
		return cli.AuthStatus{}
	}
}

func configuredKey(value string) bool {
	value = strings.TrimSpace(value)
	if env, found := strings.CutPrefix(value, "$"); found {
		return strings.TrimSpace(os.Getenv(env)) != ""
	}
	return value != "" && !strings.HasPrefix(value, "!")
}
