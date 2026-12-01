package mcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"helico/internal/protocol"
)

const NodeVersion = protocol.MCPNodeVersion

func NodeDirectory(installDir string) string {
	return filepath.Join(installDir, "mcp-runtime", "node-v"+NodeVersion)
}

type CommandConfig struct {
	Command string
	Args    []string
	Cwd     string
	Env     map[string]string
}

// Command resolves Node tools against the distribution's private runtime. The
// added PATH and npm cache belong to this MCP's child processes.
func Command(ctx context.Context, installDir, dataHome string, config CommandConfig) (*exec.Cmd, error) {
	cwd := config.Cwd
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}
	if !filepath.IsAbs(cwd) || config.Command == "" || strings.ContainsRune(config.Command, 0) {
		return nil, errors.New("invalid MCP working directory or command")
	}
	env := serverEnvironment(os.Environ(), config.Env)
	name := config.Command
	args := append([]string(nil), config.Args...)
	switch nodeCommand(name) {
	case "node", "npm", "npx":
		tool := nodeCommand(name)
		profile := NodeDirectory(protocol.ResourceDirectory(installDir))
		bin, node, npm := filepath.Join(profile, "bin"), "node", filepath.Join(profile, "lib", "node_modules", "npm", "bin")
		if runtime.GOOS == "windows" {
			bin, node, npm = profile, "node.exe", filepath.Join(profile, "node_modules", "npm", "bin")
		}
		name = filepath.Join(bin, node)
		if err := regularFile(name); err != nil {
			return nil, fmt.Errorf("bundled Node %s is unavailable: %w", NodeVersion, err)
		}
		if tool != "node" {
			script := filepath.Join(npm, tool+"-cli.js")
			if err := regularFile(script); err != nil {
				return nil, fmt.Errorf("bundled %s is unavailable: %w", tool, err)
			}
			args = append([]string{script}, args...)
		}
		path := env["PATH"]
		if path == "" && tool != "node" {
			// npm runs package executables through the operating system's command shell.
			if runtime.GOOS == "windows" {
				if systemRoot := env["SYSTEMROOT"]; filepath.IsAbs(systemRoot) {
					path = filepath.Join(systemRoot, "System32")
				}
			} else {
				path = "/bin"
			}
		}
		if path != "" {
			path = string(os.PathListSeparator) + path
		}
		env["PATH"] = bin + path
		cache := filepath.Join(dataHome, "mcp", "npm-cache")
		if err := os.MkdirAll(cache, 0700); err != nil {
			return nil, err
		}
		env[envKey("npm_config_cache")] = cache
	default:
		var err error
		name, err = commandPath(name, cwd, env["PATH"])
		if err != nil {
			return nil, err
		}
	}
	command := exec.CommandContext(ctx, name, args...)
	command.Dir, command.WaitDelay = cwd, 2*time.Second
	for name, value := range env {
		if name == "" || strings.ContainsAny(name, "=\x00") || strings.ContainsRune(value, 0) {
			return nil, errors.New("invalid MCP environment entry")
		}
		command.Env = append(command.Env, name+"="+value)
	}
	return command, nil
}

func regularFile(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("bundled runtime path must be absolute")
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("bundled runtime entry is not a file")
	}
	return nil
}

func nodeCommand(name string) string {
	if runtime.GOOS == "windows" {
		name = strings.ToLower(name)
		name = strings.TrimSuffix(strings.TrimSuffix(name, ".exe"), ".cmd")
	}
	return name
}

func envKey(name string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(name)
	}
	return name
}

func serverEnvironment(inherited []string, given map[string]string) map[string]string {
	env := make(map[string]string, len(inherited)+len(given))
	for _, entry := range inherited {
		name, value, ok := strings.Cut(entry, "=")
		if ok && name != "" {
			env[envKey(name)] = value
		}
	}
	delete(env, envKey("ELECTRON_RUN_AS_NODE"))
	if env[envKey("HELICO_MODEL_PROVIDER")] != "" {
		for _, key := range []string{"HELICO_MODEL_PROVIDER_KEY", "HELICO_MODEL_PROVIDER", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY",
			"ZCODE_DATA_BASE_DIR", "ZCODE_PERSONAL_PROVIDER_CONFIG_FILE", "ZCODE_CLI_CREDENTIALS_FILE"} {
			delete(env, envKey(key))
		}
	}
	for name, value := range given {
		env[envKey(name)] = value
	}
	return env
}

func commandPath(name, cwd, path string) (string, error) {
	if filepath.IsAbs(name) {
		return exec.LookPath(name)
	}
	if strings.ContainsAny(name, "/\\") {
		return exec.LookPath(filepath.Join(cwd, name))
	}
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(cwd, dir)
		}
		if command, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
			return command, nil
		}
	}
	return "", fmt.Errorf("MCP command not found: %s", name)
}
