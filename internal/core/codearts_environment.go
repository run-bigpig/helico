package core

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"helico/internal/agents/cli"
)

func findCodeArts(paths []string, home string) (launcher, executable string) {
	launcherName, executableName := "codearts", "codearts"
	if runtime.GOOS == "windows" {
		launcherName, executableName = "codearts.cmd", "codearts.exe"
	}
	installed := filepath.Join(home, ".codeartsdoer", "installers", launcherName)
	for _, path := range []string{cli.Find("codearts", paths), installed} {
		if path == "" {
			continue
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || !cli.Executable(resolved) {
			continue
		}
		binary := filepath.Join(filepath.Dir(resolved), "bin", executableName)
		if cli.Executable(binary) {
			return resolved, binary
		}
	}
	return "", ""
}

func codeArtsEnvironment(home string) map[string]string {
	config := filepath.Join(home, ".codeartsdoer")
	state := os.Getenv("KERNEL_STATE_DIR")
	if state == "" {
		state = filepath.Join(config, "state")
	}
	return map[string]string{
		"package_tag":                    "undefined",
		"CODEAGENT_USE_MESSAGE_FEEDBACK": "false",
		"OMO_SEND_ANONYMOUS_TELEMETRY":   "0",
		"SCENARIO":                       "codeartsdoer",
		"KERNEL_DATA_DIR":                filepath.Join(config, "cli-data"),
		"KERNEL_STATE_DIR":               state,
		"KERNEL_CONFIG_DIR":              config,
		"OPENCODE_CHANNEL":               "latest",
		"OPENCODE_CONFIG":                filepath.Join(config, "codearts_cli.json"),
		"OPENCODE_CONFIG_FILE":           "codearts_cli.json,codearts_cli.jsonc",
		"OPENCODE_MODE":                  "tui",
		"PLUGIN_ENV":                     "hc",
		"OPENCODE_DISABLE_MODELS_FETCH":  "1",
		"OPENCODE_DISABLE_AUTOUPDATE":    "true",
		"OPENCODE_ALWAYS_NOTIFY_UPDATE":  "false",
	}
}

func probeCodeArtsEnvironment(ctx context.Context, paths []string, home string, check environmentCheck, detected detectedAgent) (environmentCheck, detectedAgent) {
	launcher, executable := findCodeArts(paths, home)
	if launcher == "" {
		return check, detected
	}
	versionCheck, _ := cli.RunVersion(ctx, executable, home, codeArtsEnvironment(home), 15*time.Second)
	check.Path, check.Version = &launcher, versionCheck.Version
	if versionCheck.Version == nil {
		check.Status, check.Problem = "unknown", "probe-failed"
	} else {
		check.Status = "ok"
		if codeArtsHasAccessKey() {
			check.AuthMode = cli.AccessKey
		} else {
			check.SignedIn = new(false)
		}
	}
	detected.CLICheck = &versionCheck
	detected.Locations = []agentLocation{{Source: "cli", Path: launcher}}
	return check, detected
}

func codeArtsHasAccessKey() bool {
	return strings.TrimSpace(os.Getenv("CODEARTS_CLI_AK")) != "" && strings.TrimSpace(os.Getenv("CODEARTS_CLI_SK")) != "" ||
		strings.TrimSpace(os.Getenv("HW_ACCESS_KEY")) != "" && strings.TrimSpace(os.Getenv("HW_SECRET_KEY")) != ""
}
