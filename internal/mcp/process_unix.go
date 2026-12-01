//go:build !windows

package mcp

import (
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
)

type processScope struct {
	cmd    *exec.Cmd
	mu     sync.Mutex
	closed bool
}

func prepareProcess(cmd *exec.Cmd) (*processScope, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	scope := &processScope{cmd: cmd}
	if cmd.Cancel != nil {
		cmd.Cancel = scope.terminate
	}
	return scope, nil
}

func (scope *processScope) started() error { return nil }

func (scope *processScope) terminate() error {
	scope.mu.Lock()
	defer scope.mu.Unlock()
	return scope.stopLocked()
}

func (scope *processScope) stopLocked() error {
	if scope.closed || scope.cmd.Process == nil {
		return os.ErrProcessDone
	}
	err := syscall.Kill(-scope.cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

func (scope *processScope) kill() { _ = scope.terminate() }

func (scope *processScope) close() {
	scope.mu.Lock()
	defer scope.mu.Unlock()
	_ = scope.stopLocked()
	scope.closed = true
}
