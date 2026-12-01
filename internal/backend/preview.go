package backend

import (
	"context"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

func (b *DesktopBackend) PreviewPath(name string) (directory, base string, err error) {
	b.initialize()
	if strings.ContainsAny(name, "\x00\r\n") {
		return "", "", ErrRemoteMissing
	}
	if b.remote != nil {
		if !path.IsAbs(name) {
			return "", "", ErrRemoteMissing
		}
		name = path.Clean(name)
		return path.Dir(name), path.Base(name), nil
	}
	if runtime.GOOS == "windows" && len(name) > 3 && name[0] == '/' && name[2] == ':' {
		name = name[1:]
	}
	name = filepath.FromSlash(name)
	if !filepath.IsAbs(name) {
		return "", "", ErrRemoteMissing
	}
	name = filepath.Clean(name)
	return filepath.Dir(name), filepath.Base(name), nil
}

func (b *DesktopBackend) ReadPreview(ctx context.Context, directory, relative string) ([]byte, error) {
	b.initialize()
	read := func(source io.Reader) ([]byte, error) {
		data, err := io.ReadAll(io.LimitReader(source, MaxRemoteRead+1))
		if len(data) > MaxRemoteRead {
			return nil, ErrRemoteTooLarge
		}
		return data, err
	}
	if b.remote != nil && b.remote.location.Kind == "ssh" {
		var data []byte
		err := b.withRemoteFile(ctx, path.Join(directory, relative), MaxRemoteRead, func(real string, source io.Reader) error {
			if !strings.HasPrefix(real, strings.TrimSuffix(directory, "/")+"/") {
				return ErrRemoteMissing
			}
			var err error
			data, err = read(source)
			return err
		})
		return data, err
	}

	directory = b.FromBackendPath(directory)
	if directory == "" {
		return nil, ErrRemoteMissing
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	relative = filepath.FromSlash(relative)
	if !filepath.IsLocal(relative) {
		return nil, ErrRemoteMissing
	}
	before, err := root.Stat(relative)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, ErrRemoteNotFile
	}
	if before.Size() > MaxRemoteRead {
		return nil, ErrRemoteTooLarge
	}
	file, err := root.OpenFile(relative, os.O_RDONLY|previewNonblock, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(before, info) {
		return nil, ErrRemoteNotFile
	}
	return read(file)
}
