package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"helico/internal/agents/cli"
)

func loadWSLPath(ctx context.Context) error {
	if runtime.GOOS != "linux" || os.Getenv("WSL_DISTRO_NAME") == "" {
		return nil
	}
	shell := os.Getenv("SHELL")
	if !filepath.IsAbs(shell) || !cli.Executable(shell) {
		shell = "/bin/bash"
		if !cli.Executable(shell) {
			shell = "/bin/sh"
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	// Interactive startup loads PATH managers such as nvm. NUL delimiters keep
	// ordinary shell startup messages out of the PATH passed to child processes.
	command := exec.CommandContext(ctx, shell, "-ilc", `printf '\000'; exec /usr/bin/printenv -0 PATH`)
	command.WaitDelay = time.Second
	var output cli.ProbeBuffer
	command.Stdout = &output
	if err := command.Run(); err != nil {
		return err
	}
	data := output.Bytes()
	end := bytes.LastIndexByte(data, 0)
	if end > 0 {
		start := bytes.LastIndexByte(data[:end], 0)
		if start >= 0 && start+1 < end {
			return os.Setenv("PATH", string(data[start+1:end]))
		}
	}
	return errors.New("login shell did not return a PATH")
}
