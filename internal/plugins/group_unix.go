//go:build !windows

package plugins

import (
	"os/exec"
	"sync"
	"syscall"
)

type processGroup struct {
	pid  int
	once sync.Once
}

func (*processGroup) prepare(command *exec.Cmd) error {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return nil
}

func (g *processGroup) attach(pid int) error { g.pid = pid; return nil }

func (g *processGroup) close() {
	g.once.Do(func() {
		if g.pid > 0 {
			_ = syscall.Kill(-g.pid, syscall.SIGKILL)
		}
	})
}
