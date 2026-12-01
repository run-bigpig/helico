package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"helico/internal/fileops"
	"helico/internal/privatejson"
)

const maxInstallerSize = 2 << 30

func (u *Updater) downloadPath(asset asset) string {
	return filepath.Join(u.downloads, asset.Name)
}

func verifyDownload(path string, asset asset) error {
	want, ok := checksum(asset.Digest)
	if !ok {
		return errors.New("missing-checksum")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, io.LimitReader(file, maxInstallerSize+1))
	if err != nil {
		return err
	}
	if size > maxInstallerSize || asset.Size > 0 && size != asset.Size {
		return errors.New("incomplete")
	}
	if hex.EncodeToString(hash.Sum(nil)) != want {
		return errors.New("digest-mismatch")
	}
	return nil
}

func (u *Updater) download(ctx context.Context, candidate release, asset asset) error {
	want, ok := checksum(asset.Digest)
	if !ok {
		return errors.New("missing-checksum")
	}
	u.verified = ""
	u.change(func(state *State) { state.Status, state.Progress, state.Error = "downloading", new(0.0), nil })
	if err := os.MkdirAll(u.downloads, 0700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Minute)
	defer cancel()
	response, err := u.get(ctx, asset.URL)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.ContentLength > maxInstallerSize || asset.Size > maxInstallerSize {
		return errors.New("download-failed")
	}
	temporary, err := os.CreateTemp(u.downloads, ".installer-")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	defer temporary.Close()
	hash := sha256.New()
	progress := downloadProgress{size: asset.Size, update: func(value float64) {
		u.change(func(state *State) { state.Progress = &value })
	}}
	size, err := io.Copy(io.MultiWriter(temporary, hash, &progress), io.LimitReader(response.Body, maxInstallerSize+1))
	if err != nil {
		return err
	}
	if size > maxInstallerSize || asset.Size > 0 && size != asset.Size {
		return errors.New("incomplete")
	}
	if hex.EncodeToString(hash.Sum(nil)) != want {
		return errors.New("digest-mismatch")
	}
	if err := temporary.Sync(); err != nil {
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	path := u.downloadPath(asset)
	if err := fileops.Rename(ctx, temporary.Name(), path); err != nil {
		return err
	}
	if err := privatejson.Write(filepath.Join(u.downloads, "pending.json"), candidate); err != nil {
		return err
	}
	u.verified = path
	u.change(func(state *State) { state.Status, state.Progress = "ready", nil })
	return nil
}

type downloadProgress struct {
	size, received int64
	reported       float64
	update         func(float64)
}

func (p *downloadProgress) Write(data []byte) (int, error) {
	p.received += int64(len(data))
	if p.size > 0 {
		value := min(1, float64(p.received)/float64(p.size))
		if value-p.reported >= 0.01 {
			p.reported = value
			p.update(value)
		}
	}
	return len(data), nil
}
