package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"helico/internal/mcp"
)

// Published at https://nodejs.org/dist/v24.19.0/SHASUMS256.txt.
var checksums = map[string]string{
	"darwin-arm64":  "8294b7aa9b03997481c06babf1e8b270c859358f27da57a11509afe537ac381d",
	"darwin-amd64":  "d1b5e999db158c62fe8f7267a4476b035d8bd93b1a605bac24a3f0dd166e3316",
	"linux-arm64":   "d28c8a5bf0a808f0ed434a1dce8c54ae98f0371c0bd86ac58abc613f73e6643f",
	"linux-amd64":   "f625d97cd707df4ff96254916fbc5ff014f09c09effe5a1e0ca8f6d41a8789d4",
	"windows-amd64": "57f71ab3652e797d84acddc79c81cc9ff1c6ddb2a1974cdb83f00fee9bff4c73",
}

func main() {
	system := flag.String("goos", runtime.GOOS, "target OS")
	arch := flag.String("goarch", runtime.GOARCH, "target architecture")
	output := flag.String("out", "", "directory alongside the installed helico programs")
	flag.Parse()
	target := *system + "-" + *arch
	checksum := checksums[target]
	if checksum == "" || flag.NArg() != 0 {
		log.Fatal("unsupported MCP runtime target ", target)
	}
	if *output == "" {
		*output = filepath.Join("bin", "runtime", target)
	}
	if err := stage(*system, *arch, *output, checksum); err != nil {
		log.Fatal(err)
	}
	fmt.Println(mcp.NodeDirectory(*output))
}

func stage(system, arch, output, checksum string) error {
	target := mcp.NodeDirectory(output)
	if read, err := os.ReadFile(filepath.Join(target, ".distribution-sha256")); err == nil && strings.TrimSpace(string(read)) == checksum {
		return nil
	}
	if _, err := os.Lstat(target); err == nil {
		return fmt.Errorf("%s already exists with another checksum", target)
	}
	osPart, archPart, extension := system, arch, ".tar.gz"
	if system == "windows" {
		osPart, extension = "win", ".zip"
	}
	if arch == "amd64" {
		archPart = "x64"
	}
	release := "node-v" + mcp.NodeVersion + "-" + osPart + "-" + archPart
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	archive, err := os.CreateTemp(dir, ".archive-")
	if err != nil {
		return err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	address := "https://nodejs.org/dist/v" + mcp.NodeVersion + "/" + release + extension
	if err := fetchArchive(address, checksum, archive); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(dir, ".install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if system == "windows" {
		err = extractZip(archive, stage, release)
	} else {
		err = extractTar(archive, stage, release)
	}
	if err != nil {
		return err
	}
	for _, entry := range runtimeEntries(system) {
		if info, err := os.Stat(filepath.Join(stage, filepath.FromSlash(entry))); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("distribution is missing %s", entry)
		}
	}
	if err := os.WriteFile(filepath.Join(stage, ".distribution-sha256"), []byte(checksum+"\n"), 0644); err != nil {
		return err
	}
	if err := os.Chmod(stage, 0755); err != nil {
		return err
	}
	return os.Rename(stage, target)
}

func runtimeEntries(system string) []string {
	if system == "windows" {
		return []string{"node.exe", "node_modules/npm/bin/npm-cli.js", "node_modules/npm/bin/npx-cli.js", "LICENSE"}
	}
	return []string{"bin/node", "lib/node_modules/npm/bin/npm-cli.js", "lib/node_modules/npm/bin/npx-cli.js", "LICENSE"}
}

func fetchArchive(address, checksum string, out *os.File) error {
	client := http.Client{Timeout: 3 * time.Minute}
	response, err := client.Get(address)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("Node distribution: HTTP %d", response.StatusCode)
	}
	digest := sha256.New()
	if _, err := io.Copy(io.MultiWriter(out, digest), io.LimitReader(response.Body, 128<<20)); err != nil {
		return err
	}
	if hex.EncodeToString(digest.Sum(nil)) != checksum {
		return errors.New("Node distribution checksum does not match")
	}
	_, err = out.Seek(0, io.SeekStart)
	return err
}

func entryName(raw, prefix string) (string, error) {
	relative, found := strings.CutPrefix(strings.TrimSuffix(raw, "/"), prefix+"/")
	if !found || relative == "" || !filepath.IsLocal(filepath.FromSlash(relative)) ||
		strings.ContainsAny(relative, "\\\x00:") || path.Clean(relative) != relative {
		return "", fmt.Errorf("invalid Node distribution path %q", raw)
	}
	return relative, nil
}

func include(name string) bool {
	switch name {
	case "LICENSE", "README.md", "CHANGELOG.md", "node.exe", "bin/node", "bin/npm", "bin/npx", "npm", "npm.cmd", "npm.ps1", "npx", "npx.cmd", "npx.ps1":
		return true
	}
	return strings.HasPrefix(name, "lib/node_modules/npm/") || strings.HasPrefix(name, "node_modules/npm/")
}

func extractZip(archive *os.File, target, release string) error {
	info, err := archive.Stat()
	if err != nil {
		return err
	}
	reader, err := zip.NewReader(archive, info.Size())
	if err != nil {
		return err
	}
	for _, file := range reader.File {
		if file.FileInfo().IsDir() {
			continue
		}
		name, err := entryName(file.Name, release)
		if err != nil {
			return err
		}
		if !include(name) {
			continue
		}
		if !file.Mode().IsRegular() {
			return fmt.Errorf("unexpected Node ZIP entry %q", file.Name)
		}
		source, err := file.Open()
		if err != nil {
			return err
		}
		err = writeEntry(target, name, file.Mode(), source)
		if err = errors.Join(err, source.Close()); err != nil {
			return err
		}
	}
	return nil
}

func extractTar(archive *os.File, target, release string) error {
	compressed, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	defer compressed.Close()
	reader := tar.NewReader(compressed)
	links := map[string]string{}
	for {
		entry, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if entry.Typeflag == tar.TypeDir {
			continue
		}
		name, err := entryName(entry.Name, release)
		if err != nil {
			return err
		}
		if !include(name) {
			continue
		}
		switch entry.Typeflag {
		case tar.TypeReg:
			if err := writeEntry(target, name, entry.FileInfo().Mode(), reader); err != nil {
				return err
			}
		case tar.TypeSymlink:
			destination := path.Clean(path.Join(path.Dir(name), entry.Linkname))
			if path.IsAbs(entry.Linkname) || !include(destination) {
				return fmt.Errorf("unexpected Node runtime symlink %q", name)
			}
			links[name] = entry.Linkname
		default:
			return fmt.Errorf("unexpected Node TAR entry %q", name)
		}
	}
	data, err := json.Marshal(links)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(target, ".runtime-links.json"), data, 0644); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		for name, link := range links {
			if err := os.Symlink(filepath.FromSlash(link), filepath.Join(target, filepath.FromSlash(name))); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeEntry(directory, name string, mode os.FileMode, source io.Reader) error {
	target := filepath.Join(directory, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return err
	}
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644|mode.Perm()&0111)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, source)
	return errors.Join(err, file.Close())
}
