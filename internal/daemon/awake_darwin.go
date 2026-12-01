package daemon

import (
	"os"
	"os/exec"
	"strconv"
)

func startAwakeAssertion() (*awakeAssertion, error) {
	command := exec.Command("/usr/bin/caffeinate", "-i", "-s", "-w", strconv.Itoa(os.Getpid()))
	if err := command.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	return &awakeAssertion{done: done, release: func() { command.Process.Kill() }}, nil
}
