package daemon

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aymanbagabas/go-pty"
)

type Launch struct {
	Command   string            `json:"command"`
	Args      []string          `json:"args"`
	Cwd       string            `json:"cwd"`
	Env       map[string]string `json:"env"`
	Agent     string            `json:"agent,omitempty"`
	UpgradeID string            `json:"upgradeId,omitempty"`
	Cols      int               `json:"cols,omitempty"`
	Rows      int               `json:"rows,omitempty"`
}

type hostedProcess struct {
	pid    int
	start  uint64
	input  io.Writer
	resize func(int, int) error
	stop   func(bool) error
	wait   func() int
}

var cleanEnvKeys = strings.Fields("PATH HOME USER LOGNAME SHELL LANG LC_ALL LC_CTYPE TMPDIR TEMP TMP TZ " +
	"SYSTEMROOT SYSTEMDRIVE WINDIR COMSPEC PATHEXT USERPROFILE HOMEDRIVE HOMEPATH APPDATA LOCALAPPDATA PROGRAMDATA PROGRAMFILES USERNAME " +
	"HTTP_PROXY HTTPS_PROXY NO_PROXY ALL_PROXY NODE_EXTRA_CA_CERTS SSL_CERT_FILE SSL_CERT_DIR")

func environment(overrides map[string]string, clean bool, terminal bool) ([]string, string) {
	values := map[string]string{}
	keyFor := func(key string) string {
		if runtime.GOOS == "windows" {
			return strings.ToUpper(key)
		}
		return key
	}
	allowed := map[string]bool{}
	for _, key := range cleanEnvKeys {
		allowed[key] = true
	}
	for _, entry := range os.Environ() {
		key, value, ok := strings.Cut(entry, "=")
		if ok && (!clean || allowed[strings.ToUpper(key)]) && !strings.EqualFold(key, "ELECTRON_RUN_AS_NODE") {
			values[keyFor(key)] = value
		}
	}
	for key, value := range overrides {
		values[keyFor(key)] = value
	}
	if terminal {
		values["TERM"] = "xterm-256color"
	}
	env := make([]string, 0, len(values))
	for key, value := range values {
		env = append(env, key+"="+value)
	}
	return env, values["PATH"]
}

func executable(name, cwd, path string) (string, error) {
	if filepath.IsAbs(name) {
		return exec.LookPath(name)
	}
	if strings.ContainsAny(name, "/\\") {
		return exec.LookPath(filepath.Join(cwd, name))
	}
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(cwd, dir)
		}
		found, err := exec.LookPath(filepath.Join(dir, name))
		if err == nil {
			return found, nil
		}
	}
	return "", fmt.Errorf("command not found: %s", name)
}

func startProcess(launch Launch, terminal, clean bool, stdout, stderr *streamWriter) (hostedProcess, error) {
	env, path := environment(launch.Env, clean, terminal)
	binary, err := executable(launch.Command, launch.Cwd, path)
	if err != nil {
		return hostedProcess{}, err
	}
	if terminal {
		return startPTY(launch, binary, env, stdout)
	}
	command := exec.Command(binary, launch.Args...)
	command.Dir, command.Env = launch.Cwd, env
	command.Stdout, command.Stderr = stdout, stderr
	command.WaitDelay = time.Second
	input, err := command.StdinPipe()
	if err != nil {
		return hostedProcess{}, err
	}
	stop, release, err := StartStdioProcess(command)
	if err != nil {
		input.Close()
		return hostedProcess{}, err
	}
	return hostedProcess{
		pid:    command.Process.Pid,
		start:  portProcessStart(command.Process.Pid),
		input:  input,
		resize: func(int, int) error { return nil },
		stop:   stop,
		wait: func() int {
			_ = command.Wait()
			release()
			stdout.flush()
			stderr.flush()
			return exitStatus(command.ProcessState)
		},
	}, nil
}

// StartStdioProcess starts a command in its own process group. After waiting for
// the command, callers release the group to finish reaping any stopped children.
func StartStdioProcess(command *exec.Cmd) (stop func(bool) error, release func(), err error) {
	setProcessGroup(command)
	if err := command.Start(); err != nil {
		return nil, nil, err
	}
	stop, release = stdioProcessGroup(command.Process)
	return stop, release, nil
}

func startPTY(launch Launch, binary string, env []string, stdout *streamWriter) (hostedProcess, error) {
	terminal, err := pty.New()
	if err != nil {
		return hostedProcess{}, err
	}
	if err := terminal.Resize(launch.Cols, launch.Rows); err != nil {
		terminal.Close()
		return hostedProcess{}, err
	}
	command := terminal.Command(binary, launch.Args...)
	command.Dir, command.Env = launch.Cwd, env
	if err := command.Start(); err != nil {
		terminal.Close()
		return hostedProcess{}, err
	}
	stop := func(force bool) error { return stopGroup(command.Process, force, true) }
	release := func() {}
	if runtime.GOOS == "windows" && (launch.UpgradeID != "" || strings.HasPrefix(launch.Env[processOwnerEnv], "conversation:")) {
		stop, release = stdioProcessGroup(command.Process)
	}
	if unixTerminal, ok := terminal.(pty.UnixPty); ok {
		// The child has inherited the slave; keeping our copy open would suppress end of stream.
		_ = unixTerminal.Slave().Close()
	}
	readDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(stdout, terminal)
		stdout.flush()
		close(readDone)
	}()
	var exiting atomic.Bool
	return hostedProcess{
		pid:   command.Process.Pid,
		start: portProcessStart(command.Process.Pid),
		input: terminal,
		resize: func(cols, rows int) error {
			if exiting.Load() {
				return nil
			}
			err := terminal.Resize(cols, rows)
			if exiting.Load() {
				return nil
			}
			return err
		},
		stop: stop,
		wait: func() int {
			_ = command.Wait()
			exiting.Store(true)
			release()
			if runtime.GOOS != "windows" {
				select {
				case <-readDone:
				case <-time.After(time.Second):
				}
			}
			_ = terminal.Close()
			<-readDone
			return exitStatus(command.ProcessState)
		},
	}, nil
}

func ignoreProcessExit(err error) error {
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}
