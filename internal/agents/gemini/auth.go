package gemini

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/joho/godotenv"

	"helico/internal/agents/cli"
)

func AuthStatus(home, configDir, selected string) cli.AuthStatus {
	var local map[string]string
	for _, path := range []string{filepath.Join(home, ".gemini", ".env"), filepath.Join(home, ".env")} {
		if raw := cli.ReadAuthFile(path); raw != nil {
			local, _ = godotenv.Unmarshal(string(raw))
			break
		}
	}
	env := func(name string) string {
		if value, found := os.LookupEnv(name); found {
			return strings.TrimSpace(value)
		}
		return strings.TrimSpace(local[name])
	}
	if selected == "" {
		switch {
		case env("GOOGLE_GENAI_USE_GCA") == "true":
			selected = "oauth-personal"
		case env("GOOGLE_GENAI_USE_VERTEXAI") == "true":
			selected = "vertex-ai"
		case env("GOOGLE_GEMINI_BASE_URL") != "":
			selected = "gateway"
		case env("GEMINI_API_KEY") != "":
			selected = "gemini-api-key"
		}
	}
	switch selected {
	case "oauth-personal":
		var token struct {
			Access  string `json:"access_token"`
			Refresh string `json:"refresh_token"`
		}
		if json.Unmarshal(cli.ReadAuthFile(filepath.Join(configDir, "oauth_creds.json")), &token) == nil &&
			(token.Access != "" || token.Refresh != "") {
			return cli.AuthStatus{SignedIn: new(true)}
		}
	case "gemini-api-key", "gateway":
		if env("GEMINI_API_KEY") != "" {
			return cli.AuthStatus{Mode: cli.APIKey}
		}
		// Gemini may resolve a saved API key from its system credential store.
	case "vertex-ai":
		if env("GOOGLE_API_KEY") != "" {
			return cli.AuthStatus{Mode: cli.APIKey}
		}
		if (env("GOOGLE_CLOUD_PROJECT") != "" || env("GOOGLE_CLOUD_PROJECT_ID") != "") && env("GOOGLE_CLOUD_LOCATION") != "" &&
			hasADC(home, env("GOOGLE_APPLICATION_CREDENTIALS"), env("CLOUDSDK_CONFIG")) {
			return cli.AuthStatus{Mode: cli.ExternalProvider}
		}
	}
	return cli.AuthStatus{}
}

func hasADC(home, credentials, config string) bool {
	if credentials == "" {
		if config == "" {
			config = filepath.Join(home, ".config", "gcloud")
			if runtime.GOOS == "windows" {
				config = filepath.Join(os.Getenv("APPDATA"), "gcloud")
			}
		}
		credentials = filepath.Join(config, "application_default_credentials.json")
	}
	var file struct{ Type string }
	return json.Unmarshal(cli.ReadAuthFile(credentials), &file) == nil && file.Type != ""
}
