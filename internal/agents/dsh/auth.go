package dsh

import (
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"helico/internal/agents/cli"
)

func Home(userHome string) string {
	dir := os.Getenv("DSH_HOME")
	if relative, found := strings.CutPrefix(filepath.ToSlash(dir), "~/"); found {
		return filepath.Join(userHome, filepath.FromSlash(relative))
	}
	if dir == "" {
		return filepath.Join(userHome, ".dsh")
	}
	return dir
}

func AuthStatus(userHome string) cli.AuthStatus {
	const key = "DEEPSEEK_API_KEY"
	dir := Home(userHome)
	var stored struct {
		Refs map[string]string `yaml:"refs"`
	}
	if yaml.Unmarshal(cli.ReadAuthFile(filepath.Join(dir, ".credentials.yaml")), &stored) == nil &&
		strings.TrimSpace(stored.Refs[key]) != "" {
		return cli.AuthStatus{Mode: cli.APIKey}
	}
	if strings.TrimSpace(os.Getenv(key)) != "" {
		return cli.AuthStatus{Mode: cli.APIKey}
	}
	// Helico launches ACP with its own DSH_HOME and connects the user's
	// managed credential store. The user's original .env is outside that home.
	return cli.AuthStatus{}
}
