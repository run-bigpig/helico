package claude

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"time"

	"helico/internal/agents/cli"
	"helico/internal/process"
)

// ProbeAuth asks Claude Code which auth method it selected for this environment.
func ProbeAuth(ctx context.Context, program, home string, env map[string]string, args ...string) cli.AuthStatus {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, program, append(slices.Clone(args), "auth", "status")...)
	command.Dir, command.WaitDelay = home, time.Second
	for key, value := range env {
		command.Env = append(command.Environ(), key+"="+value)
	}
	process.HideConsole(command)
	var output cli.ProbeBuffer
	command.Stdout = &output
	exitCode := 0
	if err := command.Run(); err != nil {
		exited, ok := errors.AsType[*exec.ExitError](err)
		if !ok || ctx.Err() != nil {
			return cli.AuthStatus{}
		}
		exitCode = exited.ExitCode()
	}
	var status struct {
		LoggedIn    *bool
		AuthMethod  string
		APIProvider string
	}
	if json.Unmarshal(output.Bytes(), &status) != nil || status.LoggedIn == nil {
		return cli.AuthStatus{}
	}
	if exitCode == 1 && !*status.LoggedIn {
		return cli.AuthStatus{SignedIn: status.LoggedIn}
	}
	if exitCode != 0 || !*status.LoggedIn {
		return cli.AuthStatus{}
	}
	switch status.AuthMethod {
	case "api_key":
		return cli.AuthStatus{Mode: cli.APIKey}
	case "third_party":
		return cli.AuthStatus{Mode: cli.ExternalProvider}
	case "oauth_token":
		for _, entry := range command.Environ() {
			name, value, _ := strings.Cut(entry, "=")
			if name == "ANTHROPIC_AUTH_TOKEN" && strings.TrimSpace(value) != "" {
				return cli.AuthStatus{Mode: cli.ExternalProvider}
			}
		}
	}
	if status.APIProvider != "" && status.APIProvider != "firstParty" {
		return cli.AuthStatus{Mode: cli.ExternalProvider}
	}
	return cli.AuthStatus{SignedIn: status.LoggedIn}
}
