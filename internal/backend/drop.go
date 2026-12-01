package backend

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// PutDropped sends a desktop file or directory to the selected SSH backend.
func (b *DesktopBackend) PutDropped(ctx context.Context, local string) (string, error) {
	if !filepath.IsAbs(local) || strings.ContainsAny(local, "\x00\r\n") {
		return "", ErrRemoteMissing
	}
	b.initialize()
	if b.remote == nil || b.remote.location.Kind != "ssh" {
		return "", errors.New("the backend can read local paths")
	}
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	name := filepath.Base(local)
	real, err := filepath.EvalSymlinks(local)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return b.remote.putDropDirectory(ctx, real, name)
	}
	if !info.Mode().IsRegular() {
		return "", ErrRemoteNotFile
	}
	if info.Size() > MaxRemoteDrop {
		return "", ErrRemoteTooLarge
	}
	file, err := os.Open(real)
	if err != nil {
		return "", err
	}
	defer file.Close()
	return b.remote.putFile(ctx, "drops", name, []string{"--size", strconv.FormatInt(info.Size(), 10)}, file)
}

func (r *remoteBackend) putDropDirectory(ctx context.Context, local, name string) (string, error) {
	root, err := os.OpenRoot(local)
	if err != nil {
		return "", err
	}
	defer root.Close()
	file, err := os.CreateTemp("", "helico-drop-*.tar")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	// Stage a complete archive before the SSH helper begins receiving it.
	size, err := writeLocalDropArchive(ctx, root, name, file)
	if err != nil {
		return "", err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	return r.putFile(ctx, "drops", name, []string{"--tar", "--size", strconv.FormatInt(size, 10)}, file)
}

type dropArchiveWriter struct {
	destination io.Writer
	written     int64
}

func (w *dropArchiveWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > 2*MaxRemoteDrop-w.written {
		return 0, ErrRemoteTooLarge
	}
	size, err := w.destination.Write(p)
	w.written += int64(size)
	return size, err
}

func writeLocalDropArchive(ctx context.Context, root *os.Root, name string, destination io.Writer) (int64, error) {
	wire := &dropArchiveWriter{destination: destination}
	archive := tar.NewWriter(wire)
	remaining, entries := int64(MaxRemoteDrop), 100000
	err := fs.WalkDir(root.FS(), ".", func(relative string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entries == 0 {
			return ErrRemoteTooLarge
		}
		entries--
		info, err := entry.Info()
		if err != nil {
			return err
		}
		target := ""
		switch {
		case info.Mode().IsRegular():
			if info.Size() > remaining {
				return ErrRemoteTooLarge
			}
			remaining -= info.Size()
		case info.IsDir():
		case info.Mode()&os.ModeSymlink != 0:
			target, err = root.Readlink(filepath.FromSlash(relative))
			if err != nil {
				return err
			}
		default:
			return ErrRemoteNotFile
		}
		header, err := tar.FileInfoHeader(info, filepath.ToSlash(target))
		if err != nil {
			return err
		}
		header.Name = path.Join(name, relative)
		if info.IsDir() {
			header.Name += "/"
		}
		if err := archive.WriteHeader(header); err != nil || !info.Mode().IsRegular() {
			return err
		}
		file, err := root.Open(filepath.FromSlash(relative))
		if err != nil {
			return err
		}
		_, err = io.CopyN(archive, file, info.Size())
		return errors.Join(err, file.Close())
	})
	if err != nil {
		return 0, err
	}
	err = archive.Close()
	return wire.written, err
}
