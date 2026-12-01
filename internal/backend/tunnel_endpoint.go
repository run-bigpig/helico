package backend

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gofrs/flock"

	"helico/internal/privatejson"
)

func publishTunnelEndpoint(listen *TunnelListen, port int) (func(), error) {
	path := listen.EndpointFile
	dir := filepath.Join(filepath.Dir(path), "hosts")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	pid := os.Getpid()
	entry := filepath.Join(dir, strconv.Itoa(pid)+".json")
	endpoint := maps.Clone(listen.Endpoint)
	endpoint["pid"], endpoint["port"] = pid, port
	if err := editTunnelRegistry(dir, func() error {
		if err := privatejson.Write(entry, endpoint); err != nil {
			return err
		}
		if err := privatejson.Write(path, endpoint); err != nil {
			_ = os.Remove(entry)
			return err
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return func() {
		_ = editTunnelRegistry(dir, func() error {
			_ = os.Remove(entry)
			_, owner := readTunnelEndpoint(path)
			if owner != pid {
				return nil
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				return err
			}
			var newest json.RawMessage
			var newestAt time.Time
			for _, candidate := range entries {
				key, found := strings.CutSuffix(candidate.Name(), ".json")
				candidatePID, parseErr := strconv.Atoi(key)
				if !found || parseErr != nil || candidatePID <= 0 {
					continue
				}
				file := filepath.Join(dir, candidate.Name())
				endpoint, owner := readTunnelEndpoint(file)
				if owner != candidatePID || !tunnelProcessRunning(owner) {
					_ = os.Remove(file)
					continue
				}
				info, err := candidate.Info()
				if err == nil && (newest == nil || info.ModTime().After(newestAt)) {
					newest, newestAt = endpoint, info.ModTime()
				}
			}
			if newest != nil {
				return privatejson.Write(path, newest)
			}
			return os.Remove(path)
		})
	}, nil
}

func editTunnelRegistry(dir string, edit func() error) error {
	lock := flock.New(filepath.Join(dir, ".lock"))
	defer lock.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	held, err := lock.TryLockContext(ctx, 25*time.Millisecond)
	if err != nil {
		return err
	}
	if !held {
		return errors.New("cannot lock tunnel endpoint registry")
	}
	return edit()
}

func readTunnelEndpoint(path string) (json.RawMessage, int) {
	raw, err := os.ReadFile(path)
	var endpoint struct{ PID int }
	if err != nil || json.Unmarshal(raw, &endpoint) != nil || endpoint.PID <= 0 {
		return nil, 0
	}
	return raw, endpoint.PID
}

func tunnelProcessRunning(pid int) bool {
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	defer process.Release()
	err = process.Signal(syscall.Signal(0))
	return !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH)
}
