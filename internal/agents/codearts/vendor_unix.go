//go:build !windows

package codearts

import "os/exec"

func hideConsole(*exec.Cmd) {}
