//go:build !windows

package process

import "os/exec"

// HideConsole prevents a Windows console window opening for a child process.
func HideConsole(*exec.Cmd) {}
