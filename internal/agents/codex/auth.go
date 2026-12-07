package codex

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"

	"helico/internal/agents/cli"
	"helico/internal/process"
)

// ProbeAuth reports local configuration. It never returns credential contents or sends a model request.
func ProbeAuth(ctx context.Context, program, home, configHome string, env map[string]string, args ...string) cli.AuthStatus {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, program, append(slices.Clone(args), "login", "status")...)
	command.Dir, command.WaitDelay = home, time.Second
	for name, value := range env {
		command.Env = append(command.Environ(), name+"="+value)
	}
	process.HideConsole(command)
	var output cli.ProbeBuffer
	command.Stdout, command.Stderr = &output, &output
	exitCode := 0
	if err := command.Run(); err != nil {
		exited, ok := errors.AsType[*exec.ExitError](err)
		if !ok || ctx.Err() != nil {
			return cli.AuthStatus{}
		}
		exitCode = exited.ExitCode()
	}
	status := parseLoginStatus(exitCode, string(output.Bytes()))
	if status.SignedIn == nil && status.Mode == "" {
		return status
	}
	if !filepath.IsAbs(configHome) {
		configHome = filepath.Join(home, configHome)
	}
	if mode := externalProviderMode(filepath.Join(configHome, "config.toml")); mode != "" {
		return cli.AuthStatus{Mode: mode}
	}
	return status
}

func parseLoginStatus(exitCode int, output string) cli.AuthStatus {
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if exitCode == 1 && line == "Not logged in" {
			return cli.AuthStatus{SignedIn: new(false)}
		}
		if exitCode != 0 {
			continue
		}
		if line == "API key configured" || strings.HasPrefix(line, "API key configured - ") ||
			line == "Logged in using an API key" || strings.HasPrefix(line, "Logged in using an API key - ") ||
			line == "Logged in using Amazon Bedrock API key" || line == "Logged in using Amazon Bedrock AWS access keys" {
			return cli.AuthStatus{Mode: cli.APIKey}
		}
		switch line {
		case "Logged in using ChatGPT", "Logged in using workload identity", "Logged in using access token", "Logged in using personal access token":
			return cli.AuthStatus{SignedIn: new(true)}
		}
	}
	return cli.AuthStatus{}
}

func externalProviderMode(path string) cli.AuthMode {
	data := cli.ReadAuthFile(path)
	if data == nil {
		return ""
	}
	var config struct {
		Provider  string `toml:"model_provider"`
		Providers map[string]struct {
			BaseURL            string `toml:"base_url"`
			EnvKey             string `toml:"env_key"`
			BearerToken        string `toml:"experimental_bearer_token"`
			RequiresOpenAIAuth bool   `toml:"requires_openai_auth"`
		} `toml:"model_providers"`
	}
	if toml.Unmarshal(data, &config) != nil {
		return ""
	}
	provider, found := config.Providers[config.Provider]
	if !found || config.Provider == "" {
		return ""
	}
	if provider.EnvKey != "" {
		if strings.TrimSpace(os.Getenv(provider.EnvKey)) == "" {
			return cli.ExternalProviderIncomplete
		}
		return cli.ExternalProvider
	}
	if strings.TrimSpace(provider.BearerToken) != "" || (provider.BaseURL != "" && !provider.RequiresOpenAIAuth) {
		return cli.ExternalProvider
	}
	return ""
}
