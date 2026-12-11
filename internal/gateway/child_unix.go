//go:build !windows

package gateway

import "os/exec"

func configureChild(*exec.Cmd) {}
