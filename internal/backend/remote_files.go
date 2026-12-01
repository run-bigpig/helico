package backend

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func (b *DesktopBackend) MirrorBrowserDownload(ctx context.Context, local string) (string, error) {
	b.initialize()
	if b.remote == nil {
		return local, nil
	}
	if b.remote.location.Kind == "wsl" {
		if mapped := b.ToBackendPath(local); mapped != "" {
			return mapped, nil
		}
	}
	input, err := os.Open(local)
	if err != nil {
		return "", err
	}
	defer input.Close()
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	return b.remote.putFile(ctx, "downloads", filepath.Base(local), nil, input)
}

func (r *remoteBackend) putFile(ctx context.Context, area, name string, flags []string, input io.Reader) (string, error) {
	args := []string{r.helper, "file", "put", "--home", r.dataHome, "--area", area}
	args = append(args, flags...)
	command, err := r.command(ctx, append(args, "--", name)...)
	if err != nil {
		return "", err
	}
	command.Stdin = input
	command.WaitDelay = time.Second
	data, err := command.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 5 {
			return "", ErrRemoteTooLarge
		}
		return "", err
	}
	var saved string
	if json.Unmarshal(data, &saved) != nil || !path.IsAbs(saved) || strings.ContainsAny(saved, "\x00\r\n") {
		return "", errors.New("remote helper returned an invalid file path")
	}
	return saved, nil
}

// RemotePathIsFile reports a negative directory check. When the server cannot
// answer, the editor gets the path without a line and column suffix.
func (b *DesktopBackend) RemotePathIsFile(ctx context.Context, name string) bool {
	b.initialize()
	if b.remote == nil || b.remote.location.Kind != "ssh" || !path.IsAbs(name) || strings.ContainsRune(name, 0) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	command, err := b.remote.command(ctx, b.remote.helper, "file", "is-directory", name)
	if err != nil {
		return false
	}
	var exit *exec.ExitError
	return errors.As(command.Run(), &exit) && exit.ExitCode() == 1
}

// CopyForOpen downloads a server file into a desktop cache for the default application.
func (b *DesktopBackend) CopyForOpen(ctx context.Context, name string) (string, error) {
	var copyPath, tempPath string
	defer func() {
		if tempPath != "" {
			_ = os.Remove(tempPath)
		}
	}()
	err := b.withRemoteFile(ctx, name, MaxRemoteOpen, func(real string, reader io.Reader) error {
		filename := path.Base(real)
		if !path.IsAbs(real) || filename == "/" || !filepath.IsLocal(filename) || filepath.Base(filename) != filename || strings.ContainsRune(filename, 0) {
			return ErrRemoteMissing
		}
		sum := sha256.Sum256([]byte(b.remote.location.Host + "\x00" + real))
		dir := filepath.Join(b.local.home, "server-files", hex.EncodeToString(sum[:16]))
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		outputFile, err := os.CreateTemp(dir, ".copy-*")
		if err != nil {
			return err
		}
		tempPath = outputFile.Name()
		length, err := io.Copy(outputFile, io.LimitReader(reader, MaxRemoteOpen+1))
		if err = errors.Join(err, outputFile.Close()); err != nil {
			return err
		}
		if length > MaxRemoteOpen {
			return ErrRemoteTooLarge
		}
		copyPath = filepath.Join(dir, filename)
		return nil
	})
	if err != nil {
		return "", err
	}
	if err := os.Rename(tempPath, copyPath); err != nil {
		return "", err
	}
	return copyPath, nil
}

func (b *DesktopBackend) withRemoteFile(ctx context.Context, name string, limit int, receive func(string, io.Reader) error) error {
	b.initialize()
	if b.remote == nil || b.remote.location.Kind != "ssh" || !path.IsAbs(name) || strings.ContainsAny(name, "\x00\r\n") {
		return ErrRemoteMissing
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	command, err := b.remote.command(ctx, b.remote.helper, "file", "read", "--max-bytes", strconv.Itoa(limit), "--", name)
	if err != nil {
		return err
	}
	output, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		output.Close()
		return err
	}
	defer func() {
		cancel()
		if command.ProcessState == nil {
			_ = command.Wait()
		}
	}()
	reader := bufio.NewReaderSize(output, 32*1024)
	line, err := reader.ReadSlice('\n')
	if err != nil {
		if errors.Is(err, io.EOF) {
			var exit *exec.ExitError
			if errors.As(command.Wait(), &exit) {
				switch exit.ExitCode() {
				case 3:
					return ErrRemoteMissing
				case 4:
					return ErrRemoteNotFile
				case 5:
					return ErrRemoteTooLarge
				}
			}
		}
		return err
	}
	real := strings.TrimSuffix(string(line), "\n")
	if err := receive(real, reader); err != nil {
		return err
	}
	return command.Wait()
}
