package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"helico/internal/agents/accounts"
	"helico/internal/agents/cli"
)

var codeBuddyEnvRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

func codeBuddyAuth(home string) cli.AuthStatus {
	dir := (accounts.Homes{UserHome: home}).Config("codebuddy")
	var settings struct {
		Env          map[string]string
		APIKeyHelper string
	}
	_ = json.Unmarshal(cli.ReadAuthFile(filepath.Join(dir, "settings.json")), &settings)
	env := func(name string) string {
		if value, found := settings.Env[name]; found {
			return strings.TrimSpace(value)
		}
		return strings.TrimSpace(os.Getenv(name))
	}
	var models struct {
		Models []struct{ ID, APIKey string }
	}
	_ = json.Unmarshal(cli.ReadAuthFile(filepath.Join(dir, "models.json")), &models)
	selected := strings.TrimPrefix(env("CODEBUDDY_MODEL"), "custom-local:")
	for _, model := range models.Models {
		if model.ID == "" || selected != "" && model.ID != selected || strings.TrimSpace(model.APIKey) == "" {
			continue
		}
		missing := false
		for _, match := range codeBuddyEnvRef.FindAllStringSubmatch(model.APIKey, -1) {
			if name := match[1]; name != "CODEBUDDY_SESSION_ID" && name != "CLAUDE_SESSION_ID" && env(name) == "" {
				missing = true
				break
			}
		}
		if !missing {
			return cli.AuthStatus{Mode: cli.APIKey}
		}
		if selected != "" {
			return cli.AuthStatus{Mode: cli.ExternalProviderIncomplete}
		}
	}
	if env("CODEBUDDY_API_KEY") != "" {
		return cli.AuthStatus{Mode: cli.APIKey}
	}
	if env("CODEBUDDY_AUTH_TOKEN") != "" || strings.TrimSpace(settings.APIKeyHelper) != "" {
		return cli.AuthStatus{Mode: cli.ExternalProvider}
	}
	if codeBuddySignedIn(home) {
		return cli.AuthStatus{SignedIn: new(true)}
	}
	return cli.AuthStatus{}
}
