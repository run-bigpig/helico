package plugins

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
)

type processRunner struct {
	cmd    *exec.Cmd
	stdout io.ReadCloser
	stderr io.ReadCloser
	group  processGroup
}

func newRunner(command *exec.Cmd) (*processRunner, error) {
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := command.StderrPipe()
	if err != nil {
		stdout.Close()
		return nil, err
	}
	return &processRunner{cmd: command, stdout: stdout, stderr: stderr}, nil
}

func (r *processRunner) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		r.stdout.Close()
		r.stderr.Close()
		return err
	}
	if err := r.group.prepare(r.cmd); err != nil {
		r.stdout.Close()
		r.stderr.Close()
		return err
	}
	if err := r.cmd.Start(); err != nil {
		r.group.close()
		return err
	}
	if err := r.group.attach(r.cmd.Process.Pid); err != nil {
		_ = r.cmd.Process.Kill()
		_ = r.cmd.Wait()
		r.group.close()
		return err
	}
	return nil
}

func (r *processRunner) Wait(context.Context) error {
	defer r.group.close()
	return r.cmd.Wait()
}

func (r *processRunner) Kill(context.Context) error {
	r.group.close()
	if r.cmd.Process != nil {
		err := r.cmd.Process.Kill()
		if !errors.Is(err, os.ErrProcessDone) {
			return err
		}
	}
	return nil
}

func (r *processRunner) Stdout() io.ReadCloser { return r.stdout }
func (r *processRunner) Stderr() io.ReadCloser { return r.stderr }
func (r *processRunner) Name() string          { return r.cmd.Path }
func (r *processRunner) Diagnose(context.Context) string {
	return "Verify the executable's OS and architecture"
}

func (r *processRunner) ID() string {
	if r.cmd.Process == nil {
		return ""
	}
	return strconv.Itoa(r.cmd.Process.Pid)
}

func (*processRunner) PluginToHost(network, address string) (string, string, error) {
	return network, address, nil
}

func (*processRunner) HostToPlugin(network, address string) (string, string, error) {
	return network, address, nil
}
