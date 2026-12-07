package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"helico/internal/protocol"
)

type Launcher struct {
	home              string
	mu                sync.Mutex
	activateInstalled bool
}

var errDataOwner = errors.New("another application is using the selected data directory")

func NewLauncher(home string) *Launcher { return &Launcher{home: home} }

func CheckDataOwner(ctx context.Context, home string) error {
	endpoint, err := ReadEndpoint(home)
	if err == nil && endpoint.Product != "helico" && responds(ctx, endpoint) {
		return errDataOwner
	}
	return nil
}

func (l *Launcher) Endpoint(ctx context.Context) (protocol.CoreEndpoint, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.activateInstalled {
		endpoint, err := activateInstalledCore(ctx, l.home, func() error {
			return StartCompanion(l.home, "helico-core")
		}, installedCoreBundleMatch())
		if err == nil {
			l.activateInstalled = false
		}
		return endpoint, err
	}
	if endpoint, err := ReadEndpoint(l.home); err == nil && responds(ctx, endpoint) {
		if endpoint.Product != "helico" {
			return protocol.CoreEndpoint{}, errDataOwner
		}
		if endpoint.ProtocolVersion != protocol.Version {
			return protocol.CoreEndpoint{}, errors.New("another core is using the selected data directory")
		}
		return endpoint, nil
	}
	if err := StartCompanion(l.home, "helico-core"); err != nil {
		return protocol.CoreEndpoint{}, err
	}
	waitCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-waitCtx.Done():
			return protocol.CoreEndpoint{}, fmt.Errorf("core startup: %w (see core.log)", waitCtx.Err())
		case <-ticker.C:
			endpoint, err := ReadEndpoint(l.home)
			if err == nil && endpoint.Product == "helico" && endpoint.ProtocolVersion == protocol.Version && responds(waitCtx, endpoint) {
				return endpoint, nil
			}
		}
	}
}

func responds(ctx context.Context, endpoint protocol.CoreEndpoint) bool {
	probe, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	socket, response, err := websocket.Dial(probe, endpoint.URL(), nil)
	if err != nil {
		if response != nil && response.Body != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 512))
			_ = response.Body.Close()
		}
		return false
	}
	_ = socket.CloseNow()
	return true
}

func CompanionPath(name string) (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(filepath.Dir(executable), name), nil
}

// StartCompanion launches one of the Go programs installed alongside the caller.
func StartCompanion(home, name string) error {
	binary, err := CompanionPath(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(home, 0700); err != nil {
		return err
	}
	logName := strings.TrimPrefix(name, "helico-") + ".log"
	logFile, err := os.OpenFile(filepath.Join(home, logName), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	command := exec.Command(binary, "--home", home)
	detach(command)
	command.Stdout, command.Stderr = logFile, logFile
	if err := command.Start(); err != nil {
		return fmt.Errorf("start %s: %w", binary, err)
	}
	// Reap the companion if it exits while the parent is still running.
	go func() { _ = command.Wait() }()
	return nil
}
