// Package nodedist identifies and verifies official Node archives used on Linux backends.
package nodedist

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"helico/internal/protocol"
)

type Archive struct {
	Name   string
	SHA256 string
}

const maxArchiveBytes = 128 << 20

func Linux(arch string) (Archive, bool) {
	var sum string
	switch arch {
	case "amd64":
		arch = "x64"
		sum = "f625d97cd707df4ff96254916fbc5ff014f09c09effe5a1e0ca8f6d41a8789d4"
	case "arm64":
		sum = "d28c8a5bf0a808f0ed434a1dce8c54ae98f0371c0bd86ac58abc613f73e6643f"
	default:
		return Archive{}, false
	}
	return Archive{"node-v" + protocol.MCPNodeVersion + "-linux-" + arch + ".tar.gz", sum}, true
}

func (a Archive) URLs() []string {
	suffix := "/v" + protocol.MCPNodeVersion + "/" + a.Name
	return []string{"https://nodejs.org/dist" + suffix, "https://npmmirror.com/mirrors/node" + suffix}
}

// OpenCached returns a verified archive positioned at its first byte.
func (a Archive) OpenCached(ctx context.Context, dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	dest := filepath.Join(dir, a.Name)
	if file, err := os.Open(dest); err == nil {
		h := sha256.New()
		if n, err := io.Copy(h, io.LimitReader(file, maxArchiveBytes+1)); err == nil && n <= maxArchiveBytes && hex.EncodeToString(h.Sum(nil)) == a.SHA256 {
			if _, err = file.Seek(0, io.SeekStart); err == nil {
				return file, nil
			}
		}
		file.Close()
	}
	var failures []error
	for _, address := range a.URLs() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		download, cancel := context.WithTimeout(ctx, 4*time.Minute)
		err := a.download(download, address, dest)
		cancel()
		if err == nil {
			return os.Open(dest)
		}
		failures = append(failures, err)
	}
	return nil, errors.Join(failures...)
}

func (a Archive) download(ctx context.Context, address, dest string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", a.Name, resp.Status)
	}
	f, err := os.CreateTemp(filepath.Dir(dest), ".node-archive-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, maxArchiveBytes+1))
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if n > maxArchiveBytes || hex.EncodeToString(h.Sum(nil)) != a.SHA256 {
		return fmt.Errorf("invalid SHA-256 for %s", a.Name)
	}
	return os.Rename(f.Name(), dest)
}
