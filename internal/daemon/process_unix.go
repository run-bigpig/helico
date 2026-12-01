//go:build linux || darwin

package daemon

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func setProcessGroup(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func stdioProcessGroup(process *os.Process) (func(bool) error, func()) {
	return func(force bool) error { return stopGroup(process, force, false) }, func() {}
}

func stopGroup(process *os.Process, force, terminal bool) error {
	signal := syscall.SIGTERM
	if terminal {
		signal = syscall.SIGHUP
	}
	if force {
		signal = syscall.SIGKILL
	}
	err := syscall.Kill(-process.Pid, signal)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return ignoreProcessExit(err)
}

func exitStatus(state *os.ProcessState) int {
	if state == nil {
		return 1
	}
	wait := state.Sys().(syscall.WaitStatus)
	if wait.Signaled() {
		return 128 + int(wait.Signal())
	}
	return wait.ExitStatus()
}
