package antigravity

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

const Version = "1.4.1"

var pins = map[string]struct{ archive, sha256 string }{
	"darwin-arm64":  {"macos/agy-acp-server-1.4.1-darwin-arm64.zip", "f9bdd68291ae78c38d2141e63bc86b84e6cc7b9f60f71652c68435a7943deb17"},
	"darwin-amd64":  {"macos/agy-acp-server-1.4.1-darwin-x86_64.zip", "27e31f096874704f14167b07ef9e84cc77134615ee41d024f7b1c957add85307"},
	"linux-amd64":   {"linux/agy-acp-server-1.4.1-linux-x86_64.zip", "2e37012ceb2a5c7fc7309b6e6596234fb637ee3c62a5199f65d4cbe777871384"},
	"linux-arm64":   {"linux/agy-acp-server-1.4.1-linux-arm64.zip", "609336a1c97545487e3ddd55dbd153dc0f40f4e6534486cc1c5f4c0ebb85c2da"},
	"windows-amd64": {"windows/agy-acp-server-1.4.1-windows-x86_64.zip", "5f5b7d0328df17c128b2be338d4567b0d24e56ace8196e88794fec37d1372554"},
	"windows-arm64": {"windows/agy-acp-server-1.4.1-windows-arm64.zip", "24c52bbc12aae20f55eb53d373669412d95a9c44fd59be4ea4e355918b91fbf7"},
}

func Supported() bool {
	_, supported := pins[runtime.GOOS+"-"+runtime.GOARCH]
	return supported
}

func runtimeDirectory(data string) string {
	return filepath.Join(data, "runtimes", "antigravity-acp", Version)
}

func installed(dir string) string {
	server, harness := "agy_acp_server.par", "localharness_external"
	if runtime.GOOS == "windows" {
		server, harness = "agy_acp_server.exe", "localharness_external.exe"
	}
	for _, name := range []string{server, harness} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode()&0111 == 0 {
			return ""
		}
	}
	return filepath.Join(dir, server)
}

func Executable(data string) string {
	if !Supported() {
		return ""
	}
	return installed(runtimeDirectory(data))
}

func Install(ctx context.Context, data, localArchive string, output io.Writer) error {
	pin, supported := pins[runtime.GOOS+"-"+runtime.GOARCH]
	if !supported {
		return errors.New("Antigravity ACP does not support this platform")
	}
	target := runtimeDirectory(data)
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	lock := flock.New(filepath.Join(parent, ".install.lock"))
	defer lock.Close()
	locked, err := lock.TryLockContext(ctx, 100*time.Millisecond)
	if err != nil {
		return err
	}
	if !locked {
		return errors.New("could not lock the Antigravity runtime directory")
	}
	if installed(target) != "" {
		fmt.Fprintln(output, "Antigravity ACP "+Version+" is installed.")
		return nil
	}
	work, err := os.MkdirTemp(parent, ".install-")
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(work)
		}
	}()
	source := localArchive
	if source == "" {
		fmt.Fprintln(output, "Downloading Antigravity ACP "+Version+"…")
		source = filepath.Join(work, "runtime.zip")
		if err := download(ctx, "https://dl.google.com/agy-extensions/releases/"+pin.archive, source); err != nil {
			return err
		}
	}
	fmt.Fprintln(output, "Verifying SHA-256…")
	if err := unpack(ctx, source, pin.sha256, work); err != nil {
		return err
	}
	dir := filepath.Join(work, "runtime")
	if installed(dir) == "" {
		return errors.New("Antigravity archive is missing its server or harness")
	}
	var previous string
	if _, err := os.Lstat(target); err == nil {
		previous = filepath.Join(work, "previous")
		if err := os.Rename(target, previous); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(dir, target); err != nil {
		if previous != "" {
			if restoreErr := os.Rename(previous, target); restoreErr != nil {
				cleanup = false
				return errors.Join(err, fmt.Errorf("restore the previous runtime from %s: %w", previous, restoreErr))
			}
		}
		return err
	}
	fmt.Fprintln(output, "Antigravity ACP "+Version+" is installed.")
	return nil
}

const maxArchive = 512 << 20
const maxUnpacked = 2 << 30

func download(ctx context.Context, url, destination string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 15 * time.Minute}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.ContentLength > maxArchive {
		return fmt.Errorf("Antigravity download returned %s (%d bytes)", response.Status, response.ContentLength)
	}
	file, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	size, copyErr := io.Copy(file, io.LimitReader(response.Body, maxArchive+1))
	if size > maxArchive {
		copyErr = errors.New("Antigravity download exceeded its size limit")
	}
	return errors.Join(copyErr, file.Close())
}

func unpack(ctx context.Context, source, expected string, work string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, io.LimitReader(input, maxArchive+1))
	if err != nil {
		return err
	}
	if size > maxArchive || hex.EncodeToString(hash.Sum(nil)) != expected {
		return errors.New("Antigravity download checksum mismatch")
	}
	archive, err := zip.NewReader(input, size)
	if err != nil {
		return err
	}
	dir := filepath.Join(work, "runtime")
	var unpacked uint64
	for _, entry := range archive.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name
		if entry.FileInfo().IsDir() {
			name = strings.TrimSuffix(name, "/")
		}
		name, err := filepath.Localize(name)
		if err != nil {
			return err
		}
		target := filepath.Join(dir, name)
		if entry.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0700); err != nil {
				return err
			}
			continue
		}
		if !entry.Mode().IsRegular() || entry.UncompressedSize64 > maxUnpacked-unpacked {
			return errors.New("invalid Antigravity archive entry " + entry.Name)
		}
		unpacked += entry.UncompressedSize64
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		if err := extractEntry(entry, target); err != nil {
			return err
		}
	}
	return nil
}

func extractEntry(entry *zip.File, path string) error {
	in, err := entry.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, io.LimitReader(in, int64(entry.UncompressedSize64)+1))
	return errors.Join(copyErr, out.Close())
}
