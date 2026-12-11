package remotebundle

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var programs = []string{
	"helico-core", "helico-daemon", "helico-helper",
	"helico-channel-gateway", "helico-gateway", "helico-mcp", "helico-image",
}

func Available(dir string) bool {
	if info, err := os.Stat(dir + ".tar.gz"); err == nil && info.Mode().IsRegular() && info.Size() != 0 {
		return true
	}
	for _, name := range programs {
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return false
		}
	}
	return true
}

func Fingerprint(dir string) (string, error) {
	hash := sha256.New()
	if strings.HasSuffix(dir, ".tar.gz") {
		archive, err := os.Open(dir)
		if err != nil {
			return "", err
		}
		defer archive.Close()
		if _, err := io.Copy(hash, archive); err != nil {
			return "", err
		}
		return hex.EncodeToString(hash.Sum(nil)[:12]), nil
	}
	err := visitBundle(dir, func(name string, info os.FileInfo, content io.Reader) error {
		_, _ = fmt.Fprintf(hash, "%s\x00%d\x00%d\x00", name, info.Mode(), info.Size())
		_, err := io.Copy(hash, content)
		return err
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)[:12]), nil
}

func WriteTar(dir string, destination io.Writer) error {
	if strings.HasSuffix(dir, ".tar.gz") {
		compressed, err := os.Open(dir)
		if err != nil {
			return err
		}
		defer compressed.Close()
		archive, err := gzip.NewReader(compressed)
		if err != nil {
			return err
		}
		defer archive.Close()
		_, err = io.Copy(destination, archive)
		return err
	}
	archive := tar.NewWriter(destination)
	err := visitBundle(dir, func(name string, info os.FileInfo, content io.Reader) error {
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name = name
		header.ModTime = time.Unix(0, 0)
		header.AccessTime, header.ChangeTime = time.Time{}, time.Time{}
		header.Uid, header.Gid, header.Uname, header.Gname = 0, 0, "", ""
		header.Mode = 0700
		if err := archive.WriteHeader(header); err != nil {
			return err
		}
		_, err = io.Copy(archive, content)
		return err
	})
	if err != nil {
		return err
	}
	return archive.Close()
}

func visitBundle(dir string, visit func(string, os.FileInfo, io.Reader) error) error {
	for _, name := range programs {
		filename := filepath.Join(dir, name)
		info, err := os.Lstat(filename)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("invalid bundled program %s", name)
		}
		f, err := os.Open(filename)
		if err != nil {
			return err
		}
		if err := errors.Join(visit(name, info, f), f.Close()); err != nil {
			return err
		}
	}

	return nil
}
