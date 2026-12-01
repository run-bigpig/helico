package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"helico/internal/protocol"
)

func WritableMacBundle(executable string) string {
	bundle := filepath.Dir(filepath.Dir(filepath.Dir(executable)))
	if !strings.HasSuffix(bundle, ".app") || executable != filepath.Join(bundle, "Contents", "MacOS", "helico") ||
		unix.Access(filepath.Dir(bundle), unix.W_OK) != nil {
		return ""
	}
	return bundle
}

func ReplaceMacBundle(ctx context.Context, bundle, installer string, args []string) error {
	stage, err := os.MkdirTemp(filepath.Dir(bundle), ".helico-update-")
	if err != nil {
		return err
	}
	keepPrevious := false
	defer func() {
		if !keepPrevious {
			_ = os.RemoveAll(stage)
		}
	}()
	mount, err := os.MkdirTemp("", "helico-dmg-")
	if err != nil {
		return err
	}
	defer os.Remove(mount)
	if err := runMacUpdate(ctx, "/usr/bin/hdiutil", "attach", "-readonly", "-nobrowse", "-mountpoint", mount, installer); err != nil {
		return err
	}
	defer func() {
		detach, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = runMacUpdate(detach, "/usr/bin/hdiutil", "detach", mount)
	}()
	next := filepath.Join(stage, "helico.app")
	if err := runMacUpdate(ctx, "/usr/bin/ditto", filepath.Join(mount, "helico.app"), next); err != nil {
		return err
	}
	if err := runMacUpdate(ctx, "/usr/bin/codesign", "--verify", "--deep", "--strict", next); err != nil {
		return err
	}
	id, err := exec.CommandContext(ctx, "/usr/libexec/PlistBuddy", "-c", "Print CFBundleIdentifier",
		filepath.Join(next, "Contents", "Info.plist")).Output()
	if err != nil || strings.TrimSpace(string(id)) != protocol.DesktopID {
		return errors.New("invalid-bundle")
	}
	launch := filepath.Join(bundle, "Contents", "MacOS", "helico")
	if info, err := os.Stat(filepath.Join(next, "Contents", "MacOS", "helico")); err != nil ||
		!info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return errors.New("invalid-bundle")
	}
	if err := unix.RenameatxNp(unix.AT_FDCWD, next, unix.AT_FDCWD, bundle, unix.RENAME_SWAP); err != nil {
		return err
	}
	keepPrevious = true
	start := exec.Command(launch, args...)
	if err := start.Start(); err != nil {
		rollback := unix.RenameatxNp(unix.AT_FDCWD, next, unix.AT_FDCWD, bundle, unix.RENAME_SWAP)
		keepPrevious = rollback != nil
		return errors.Join(err, rollback)
	}
	_ = start.Process.Release()
	return nil
}

func runMacUpdate(ctx context.Context, name string, args ...string) error {
	command := exec.CommandContext(ctx, name, args...)
	command.Stdout, command.Stderr = os.Stdout, os.Stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(name), err)
	}
	return nil
}
