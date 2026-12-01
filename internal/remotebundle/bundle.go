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

	"helico/internal/plugins"
)

var programs = []string{
	"helico-core", "helico-daemon", "helico-helper",
	"helico-channel-gateway", "helico-mcp",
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
		if content == nil {
			return nil
		}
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
		if info.Mode().IsRegular() && strings.Contains(name, "/") {
			header.Mode = 0600
		}
		if err := archive.WriteHeader(header); err != nil {
			return err
		}
		if content != nil {
			_, err = io.Copy(archive, content)
		}
		return err
	})
	if err != nil {
		return err
	}
	return archive.Close()
}

func visitBundle(dir string, visit func(string, os.FileInfo, io.Reader) error) error {
	entry := func(filename string, info os.FileInfo) error {
		name, err := filepath.Rel(dir, filename)
		if err != nil {
			return err
		}
		if info.IsDir() {
			return visit(filepath.ToSlash(name), info, nil)
		}
		f, err := os.Open(filename)
		if err != nil {
			return err
		}
		defer f.Close()
		return visit(filepath.ToSlash(name), info, f)
	}
	for _, name := range programs {
		filename := filepath.Join(dir, filepath.FromSlash(name))
		info, err := os.Lstat(filename)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("invalid bundled program %s", name)
		}
		if err := entry(filename, info); err != nil {
			return err
		}
	}
	bundled := filepath.Join(dir, plugins.BundledDirectory)
	if info, err := os.Lstat(bundled); err == nil && info.IsDir() {
		filename := plugins.BundledPackage(dir, plugins.DefaultPluginID)
		packageInfo, err := os.Lstat(filename)
		if err != nil {
			return err
		}
		if !packageInfo.Mode().IsRegular() || packageInfo.Size() == 0 {
			return fmt.Errorf("invalid bundled plugin %s", plugins.DefaultPluginID)
		}
		if err := entry(bundled, info); err != nil {
			return err
		}
		return entry(filename, packageInfo)
	} else if !os.IsNotExist(err) {
		return errors.New("invalid bundled recommendations directory")
	}
	return nil
}
