package main

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/gofrs/flock"
)

func launchAppImage(args []string) error {
	mount := os.Getenv("APPDIR")
	if !filepath.IsAbs(mount) {
		return errors.New("AppImage mount is unavailable")
	}
	pack := filepath.Join(mount, "usr", "lib", "helico")
	digest, err := os.ReadFile(filepath.Join(pack, "payload.sha256"))
	if err != nil {
		return err
	}
	id := strings.TrimSpace(string(digest))
	expected, err := hex.DecodeString(id)
	if err != nil || len(expected) != sha256.Size {
		return errors.New("invalid AppImage payload digest")
	}
	parent, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	cache := filepath.Join(parent, "helico", "appimage")
	if err := os.MkdirAll(cache, 0700); err != nil {
		return err
	}
	release := filepath.Join(cache, id)
	binary := filepath.Join(release, "helico")
	if err := stageAppImage(pack, cache, release, id); err != nil {
		return err
	}
	return syscall.Exec(binary, append([]string{binary}, args...), os.Environ())
}

func stageAppImage(pack, cache, release, id string) error {
	lock := flock.New(filepath.Join(cache, id+".lock"))
	if err := lock.Lock(); err != nil {
		return err
	}
	defer lock.Close()
	binary := filepath.Join(release, "helico")
	if info, err := os.Stat(binary); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
		return nil
	}
	archive, err := os.Open(filepath.Join(pack, "payload.tar"))
	if err != nil {
		return err
	}
	defer archive.Close()
	stage, err := os.MkdirTemp(cache, ".stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	root, err := os.OpenRoot(stage)
	if err != nil {
		return err
	}
	defer root.Close()
	hash := sha256.New()
	reader := io.TeeReader(archive, hash)
	if err := unpackAppImage(root, tar.NewReader(reader)); err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, reader); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != id {
		return errors.New("AppImage payload checksum mismatch")
	}
	for _, exe := range []string{"helico", "helico-core", "helico-daemon", "helico-mcp", "helico-image"} {
		info, err := root.Stat(exe)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return fmt.Errorf("AppImage payload is missing %s", exe)
		}
	}
	return os.Rename(stage, release)
}

func unpackAppImage(root *os.Root, archive *tar.Reader) error {
	for {
		entry, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(entry.Name)
		if !filepath.IsLocal(name) {
			return fmt.Errorf("invalid AppImage path %q", entry.Name)
		}
		if err := root.MkdirAll(path.Dir(name), 0700); err != nil {
			return err
		}
		switch entry.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, 0700); err != nil {
				return err
			}
		case tar.TypeReg:
			mode := os.FileMode(0600) | os.FileMode(entry.Mode)&0100
			output, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
			if err != nil {
				return err
			}
			_, err = io.Copy(output, archive)
			if err := errors.Join(err, output.Close()); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if filepath.IsAbs(entry.Linkname) || !filepath.IsLocal(path.Join(path.Dir(name), entry.Linkname)) {
				return fmt.Errorf("invalid AppImage link %q", entry.Name)
			}
			if err := root.Symlink(entry.Linkname, name); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported AppImage archive entry %q", entry.Name)
		}
	}
}
