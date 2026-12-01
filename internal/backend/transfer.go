package backend

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

const (
	MaxRemoteRead = 32 * 1024 * 1024
	MaxRemoteDrop = 100 * 1024 * 1024
	MaxRemoteOpen = 100 * 1024 * 1024
)

var (
	ErrRemoteMissing  = errors.New("missing")
	ErrRemoteNotFile  = errors.New("not-a-file")
	ErrRemoteTooLarge = errors.New("too-large")
)

func ReadRemoteFile(path string, limit int64, output io.Writer) error {
	if !filepath.IsAbs(path) || strings.ContainsAny(path, "\x00\n\r") {
		return ErrRemoteMissing
	}
	if limit < 0 || limit > MaxRemoteOpen {
		return ErrRemoteTooLarge
	}
	real, err := filepath.EvalSymlinks(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrRemoteMissing
	}
	if err != nil {
		return err
	}
	info, err := os.Stat(real)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return ErrRemoteNotFile
	}
	if info.Size() > limit {
		return ErrRemoteTooLarge
	}
	file, err := os.Open(real)
	if err != nil {
		return err
	}
	defer file.Close()
	var data bytes.Buffer
	if _, err := io.Copy(&data, io.LimitReader(file, limit+1)); err != nil {
		return err
	}
	if int64(data.Len()) > limit {
		return ErrRemoteTooLarge
	}
	if strings.ContainsAny(real, "\n\r") {
		return ErrRemoteMissing
	}
	if _, err := fmt.Fprintln(output, real); err != nil {
		return err
	}
	_, err = io.Copy(output, &data)
	return err
}

func ReceiveRemoteDrop(home, area, name string, archive bool, size int64, input io.Reader) (string, error) {
	if area != "drops" && area != "downloads" {
		return "", errors.New("invalid remote drop area")
	}
	if name == "." || !filepath.IsLocal(name) || name != filepath.Base(name) || strings.ContainsAny(name, "\\\x00") {
		return "", errors.New("invalid remote drop name")
	}
	var transfer *io.LimitedReader
	if size >= 0 {
		limit := int64(MaxRemoteDrop)
		if archive {
			limit *= 2
		}
		if size > limit {
			return "", ErrRemoteTooLarge
		}
		transfer = &io.LimitedReader{R: input, N: size + 1}
		input = transfer
	}
	base := filepath.Join(home, area)
	if err := os.MkdirAll(base, 0700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(base, ".incoming-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	if archive {
		err = receiveDropArchive(root, name, input)
	} else {
		err = writeDropFile(root, name, 0600, input, MaxRemoteDrop)
	}
	if closeErr := root.Close(); err == nil {
		err = closeErr
	}
	if err == nil && transfer != nil && transfer.N != 1 {
		err = errors.New("incomplete remote drop")
	}
	if err != nil {
		return "", err
	}
	destination := filepath.Join(base, uuid.NewString())
	if err := os.Rename(dir, destination); err != nil {
		return "", err
	}
	return filepath.Join(destination, name), nil
}

func writeDropFile(root *os.Root, name string, mode fs.FileMode, input io.Reader, maxBytes int64) error {
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode.Perm())
	if err != nil {
		return err
	}
	count, err := io.Copy(file, io.LimitReader(input, maxBytes+1))
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if count > maxBytes {
		return ErrRemoteTooLarge
	}
	return nil
}

func receiveDropArchive(root *os.Root, name string, input io.Reader) error {
	// Compressing, unpacking and retrying happen in separate processes. Cap both
	// the wire bytes and file contents even if the source changes during upload.
	limited := &io.LimitedReader{R: input, N: 2*MaxRemoteDrop + 1}
	reader := tar.NewReader(limited)
	remaining := int64(MaxRemoteDrop)
	type symlink struct{ name, target string }
	var symlinks []symlink
	for files := 0; ; files++ {
		entry, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if files == 100000 || entry.Size < 0 || entry.Size > remaining || limited.N <= 0 {
			return ErrRemoteTooLarge
		}
		remaining -= entry.Size
		path := filepath.Clean(filepath.FromSlash(entry.Name))
		if !filepath.IsLocal(filepath.FromSlash(entry.Name)) || !filepath.IsLocal(path) ||
			path != name && !strings.HasPrefix(path, name+string(filepath.Separator)) {
			return errors.New("unexpected path in remote drop")
		}
		if err := root.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		switch entry.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(path, 0700)
		case tar.TypeReg:
			mode := fs.FileMode(entry.Mode)&0100 | 0600
			err = writeDropFile(root, path, mode, reader, entry.Size)
		case tar.TypeSymlink:
			// Create symlinks after extracting directories and files so none is
			// traversed while receiving bytes from the archive.
			symlinks = append(symlinks, symlink{path, entry.Linkname})
		case tar.TypeLink:
			target := filepath.Clean(filepath.FromSlash(entry.Linkname))
			if !filepath.IsLocal(target) || !strings.HasPrefix(target, name+string(filepath.Separator)) {
				return errors.New("invalid hard link in remote drop")
			}
			err = root.Link(target, path)
		default:
			return errors.New("unsupported entry in remote drop")
		}
		if err != nil {
			return err
		}
	}
	if _, err := io.Copy(io.Discard, limited); err != nil {
		return err
	}
	if limited.N <= 0 {
		return ErrRemoteTooLarge
	}
	for _, link := range symlinks {
		if err := root.Symlink(link.target, link.name); err != nil {
			return err
		}
	}
	info, err := root.Stat(name)
	if err != nil || !info.IsDir() {
		return errors.New("remote archive did not contain the requested folder")
	}
	return nil
}
