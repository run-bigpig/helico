package claude

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// NormalizeGitBashPath fixes a Git Bash GUI path for this process and its children.
func NormalizeGitBashPath() error {
	if runtime.GOOS != "windows" {
		return nil
	}
	const variable = "CLAUDE_CODE_GIT_BASH_PATH"
	launcher := strings.Trim(strings.TrimSpace(os.Getenv(variable)), `"`)
	if !strings.EqualFold(filepath.Base(launcher), "git-bash.exe") {
		return nil
	}
	shell := filepath.Join(filepath.Dir(launcher), "bin", "bash.exe")
	if info, err := os.Stat(shell); err == nil && info.Mode().IsRegular() && filepath.IsAbs(shell) {
		return os.Setenv(variable, shell)
	}
	// Let Claude Code locate Bash when the configured Git installation is missing.
	return os.Unsetenv(variable)
}
