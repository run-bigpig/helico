// Package opencode locates and probes the OpenCode CLI.
package opencode

import (
	"context"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"helico/internal/agents/cli"
)

// Compatible reports whether the version supports OpenCode 2 ACP.
func Compatible(version string) bool {
	major, _, _ := strings.Cut(version, ".")
	value, err := strconv.Atoi(major)
	return err == nil && value >= 2
}

// ProbeVersion checks the installed version with automatic updates disabled.
func ProbeVersion(ctx context.Context, path string) cli.Check {
	check, _ := cli.RunVersion(ctx, path, "", map[string]string{"OPENCODE_DISABLE_AUTOUPDATE": "1"}, 30*time.Second)
	return check
}

// Find searches for OpenCode and resolves its platform launcher.
func Find(paths []string) (launcher, program string) {
	for _, dir := range paths {
		if dir == "" {
			continue
		}
		dir, err := filepath.Abs(dir)
		if err != nil {
			continue
		}
		launcher := cli.Find("opencode", []string{dir})
		if launcher == "" {
			continue
		}
		if runtime.GOOS != "windows" || strings.EqualFold(filepath.Ext(launcher), ".exe") {
			return launcher, launcher
		}
		// npm's postinstall places the selected platform binary at this path.
		program := filepath.Join(cli.NodeModules(launcher), "@opencode", "cli", "bin", "opencode.exe")
		if cli.Executable(program) {
			return launcher, program
		}
	}
	return "", ""
}
