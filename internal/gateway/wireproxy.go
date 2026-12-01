package gateway

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"helico/internal/fileops"
)

const wireproxyVersion = "v1.1.3"

type wireproxyAsset struct{ name, hash string }

var wireproxyAssets = map[string]wireproxyAsset{
	"darwin-arm64":  {"wireproxy_darwin_arm64.tar.gz", "28d34342c48c309b628d9c06ab4efc05b82fba49821f360605c02139c02547a5"},
	"darwin-amd64":  {"wireproxy_darwin_amd64.tar.gz", "5d89742a0f381d9508d3ad828a0d300dceee24fa49015427eaff42a23f7a50bd"},
	"linux-amd64":   {"wireproxy_linux_amd64.tar.gz", "e88c1d090740373fc606c1bafd81d9a5eadc642cce5667616e20e9d7a444f51c"},
	"linux-arm64":   {"wireproxy_linux_arm64.tar.gz", "370e00bd2167960d1ecd1c3c1439715bbaa94a0a110a2040468670c9af6021b6"},
	"windows-amd64": {"wireproxy_windows_amd64.tar.gz", "bce041ea9fe0f8a3351301dcbe29cdf6a523bb25cf9c62f17ebb5699a8051d0f"},
	"windows-arm64": {"wireproxy_windows_amd64.tar.gz", "bce041ea9fe0f8a3351301dcbe29cdf6a523bb25cf9c62f17ebb5699a8051d0f"},
}

func fetchWireproxy(ctx context.Context, asset wireproxyAsset) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	address := "https://github.com/windtf/wireproxy/releases/download/" + wireproxyVersion + "/" + asset.name
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("wireproxy download returned HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 32*1024*1024))
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(data)
	if hex.EncodeToString(hash[:]) != asset.hash {
		return nil, errors.New("wireproxy archive checksum mismatch")
	}
	return data, nil
}

func unpackWireproxy(ctx context.Context, data []byte, filename, target string) error {
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer reader.Close()
	archive := tar.NewReader(reader)
	for {
		entry, err := archive.Next()
		if err == io.EOF {
			return errors.New("wireproxy executable is missing from the archive")
		}
		if err != nil {
			return err
		}
		if strings.TrimPrefix(entry.Name, "./") != filename || entry.Typeflag != tar.TypeReg || entry.Size <= 0 || entry.Size > 64*1024*1024 {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		temp, err := os.CreateTemp(filepath.Dir(target), ".wireproxy-*")
		if err != nil {
			return err
		}
		defer os.Remove(temp.Name())
		_, copyErr := io.Copy(temp, archive)
		modeErr := temp.Chmod(0700)
		closeErr := temp.Close()
		if err := errors.Join(copyErr, modeErr, closeErr); err != nil {
			return err
		}
		return fileops.Rename(ctx, temp.Name(), target)
	}
}

func runRelay(ctx context.Context, dir string, config RelayConfig, port int, update func(string, string, *int64)) {
	asset, supported := wireproxyAssets[runtime.GOOS+"-"+runtime.GOARCH]
	if !supported {
		update("failed", "unsupported-platform", nil)
		return
	}
	filename, target := "wireproxy", "wireproxy-"+wireproxyVersion
	if runtime.GOOS == "windows" {
		filename += ".exe"
		target += ".exe"
	}
	program := filepath.Join(dir, "bin", target)
	if info, err := os.Stat(program); err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		update("downloading", "", nil)
		data, err := fetchWireproxy(ctx, asset)
		if err == nil {
			err = unpackWireproxy(ctx, data, filename, program)
		}
		if err != nil {
			update("failed", "download-failed", nil)
			return
		}
	}
	path := filepath.Join(dir, "relay-wireproxy.conf")
	if err := os.WriteFile(path, []byte(config.computerTunnel(port)), 0600); err != nil {
		update("failed", err.Error(), nil)
		return
	}
	delays := []time.Duration{time.Second, 5 * time.Second, 30 * time.Second, time.Minute}
	attempt := 0
	for ctx.Err() == nil {
		err := wireproxyProcess(ctx, program, path, func(state string, handshake *int64) {
			if state == "connected" {
				attempt = 0
			}
			update(state, "", handshake)
		})
		if ctx.Err() != nil {
			return
		}
		update("failed", err.Error(), nil)
		delay := delays[min(attempt, len(delays)-1)]
		attempt++
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func wireproxyProcess(ctx context.Context, program, path string, update func(string, *int64)) error {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	address := listener.Addr().String()
	_ = listener.Close()
	cmd := exec.CommandContext(ctx, program, "-c", path, "-i", address, "-s")
	configureChild(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	update("waiting", nil)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	client := &http.Client{Transport: &http.Transport{}, Timeout: 2 * time.Second}
	defer client.CloseIdleConnections()
	var previous int64
	lastState := "waiting"
	for {
		select {
		case err := <-done:
			if err == nil {
				err = errors.New("wireproxy exited")
			}
			return err
		case <-ctx.Done():
			<-done
			return ctx.Err()
		case <-ticker.C:
			at := wireproxyHandshake(ctx, client, address)
			state := "waiting"
			var instant *int64
			if at > 0 {
				instant = &at
				if time.Since(time.UnixMilli(at)) < 3*time.Minute {
					state = "connected"
				}
			}
			if state != lastState || at != previous {
				update(state, instant)
				lastState, previous = state, at
			}
		}
	}
}

func wireproxyHandshake(ctx context.Context, client *http.Client, address string) int64 {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/metrics", nil)
	if err != nil {
		return 0
	}
	response, err := client.Do(request)
	if err != nil {
		return 0
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return 0
	}
	var latest int64
	reader := bufio.NewScanner(io.LimitReader(response.Body, 1<<20))
	for reader.Scan() {
		if value, found := strings.CutPrefix(reader.Text(), "last_handshake_time_sec="); found {
			if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds <= time.Now().Add(time.Minute).Unix() {
				latest = max(latest, seconds)
			}
		}
	}
	return latest * 1000
}
