//go:build !windows

package gateway

import (
	"errors"
	"os/exec"
	"syscall"
)

func configureChild(*exec.Cmd) {}

func portInUse(err error) bool { return errors.Is(err, syscall.EADDRINUSE) }
