package update

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"helico/internal/fileops"
)

func ReplaceAppImage(ctx context.Context, current, installer string, args []string) error {
	image, err := filepath.EvalSymlinks(current)
	if err != nil {
		return err
	}
	running, err := os.Stat(image)
	if err != nil {
		return err
	}
	if !running.Mode().IsRegular() || running.Mode().Perm()&0111 == 0 {
		return errors.New("not-appimage")
	}
	input, err := os.Open(installer)
	if err != nil {
		return err
	}
	defer input.Close()
	stage, err := os.MkdirTemp(filepath.Dir(image), ".helico-update-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	temporary := filepath.Join(stage, "AppImage")
	next, err := os.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, running.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(next, input)
	if err == nil {
		err = next.Sync()
	}
	if err := errors.Join(err, next.Close()); err != nil {
		return err
	}
	backup := filepath.Join(stage, "previous")
	if err := os.Link(image, backup); err != nil {
		return err
	}
	previous := image + ".previous"
	if err := fileops.Rename(ctx, backup, previous); err != nil {
		return err
	}
	if err := fileops.Rename(ctx, temporary, image); err != nil {
		return err
	}
	start := exec.Command(image, args...)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "APPDIR=") && !strings.HasPrefix(entry, "APPIMAGE=") && !strings.HasPrefix(entry, "OWD=") {
			start.Env = append(start.Env, entry)
		}
	}
	if err := start.Start(); err != nil {
		return errors.Join(err, fileops.Rename(context.Background(), previous, image))
	}
	_ = start.Process.Release()
	return nil
}
