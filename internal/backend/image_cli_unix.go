//go:build !windows

package backend

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// RegisterImageCLI exposes the companion installed with a portable app or a remote runtime.
func RegisterImageCLI(home, dataHome string) error {
	binary, err := CompanionPath("helico-image")
	if err != nil {
		return err
	}
	cache, _ := os.UserCacheDir()
	managed := func(path string) bool {
		base := filepath.Dir(path)
		parent := filepath.Dir(base)
		return parent == filepath.Join(dataHome, "runtime") ||
			cache != "" && parent == filepath.Join(cache, "helico", "appimage") ||
			runtime.GOOS == "darwin" && filepath.Base(base) == "MacOS" && filepath.Base(parent) == "Contents" &&
				strings.EqualFold(filepath.Base(filepath.Dir(parent)), "helico.app")
	}
	if !managed(binary) {
		return nil
	}
	if info, err := os.Stat(binary); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return nil
	}
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return err
	}
	link := filepath.Join(binDir, "helico-image")
	previous, err := os.Readlink(link)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return os.Symlink(binary, link)
	case err != nil || filepath.Base(previous) != "helico-image" || !managed(previous):
		return errors.New("helico-image already exists in the user bin directory")
	case binary == previous:
		return nil
	}
	temp, err := os.MkdirTemp(binDir, ".helico-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	staged := filepath.Join(temp, "helico-image")
	if err := os.Symlink(binary, staged); err != nil {
		return err
	}
	return os.Rename(staged, link)
}
