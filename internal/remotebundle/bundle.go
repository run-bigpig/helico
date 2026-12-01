package remotebundle

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"helico/internal/plugins"
	"helico/internal/protocol"
)

const NodePath = "mcp-runtime/node-v" + protocol.MCPNodeVersion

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
	err := visitBundle(dir, func(name string, info os.FileInfo, link string, content io.Reader) error {
		if info == nil {
			_, _ = fmt.Fprintf(hash, "%s\x00%s\x00", name, link)
			return nil
		}
		_, _ = fmt.Fprintf(hash, "%s\x00%d\x00%d\x00%s\x00", name, info.Mode(), info.Size(), link)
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
	err := visitBundle(dir, func(name string, info os.FileInfo, link string, content io.Reader) error {
		if info == nil {
			return archive.WriteHeader(&tar.Header{Name: name, Linkname: link, Typeflag: tar.TypeSymlink, Mode: 0700})
		}
		header, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		header.Name = name
		header.ModTime = time.Unix(0, 0)
		header.AccessTime, header.ChangeTime = time.Time{}, time.Time{}
		header.Uid, header.Gid, header.Uname, header.Gname = 0, 0, "", ""
		header.Mode = 0700
		executable := !strings.Contains(name, "/") ||
			name == NodePath+"/bin/node" || strings.HasSuffix(name, "/npm/bin/npm-cli.js") || strings.HasSuffix(name, "/npm/bin/npx-cli.js")
		if info.Mode().IsRegular() && !executable && info.Mode().Perm()&0111 == 0 {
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

func visitBundle(dir string, visit func(string, os.FileInfo, string, io.Reader) error) error {
	var links map[string]string
	node := filepath.Join(dir, filepath.FromSlash(NodePath))
	if data, err := os.ReadFile(filepath.Join(node, ".runtime-links.json")); err == nil {
		if err := json.Unmarshal(data, &links); err != nil || links == nil {
			return errors.New("invalid Node runtime link manifest")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	validLink := func(name, link string) bool {
		resolved := path.Clean(path.Join(path.Dir(name), link))
		return !path.IsAbs(link) && strings.HasPrefix(resolved, NodePath+"/") && !strings.ContainsAny(link, ":\\\x00")
	}
	entry := func(filename string, info os.FileInfo) error {
		name, err := filepath.Rel(dir, filename)
		if err != nil || !filepath.IsLocal(name) {
			return errors.New("remote runtime entry is outside the bundle")
		}
		name = filepath.ToSlash(name)
		if relative, match := strings.CutPrefix(name, NodePath+"/"); match {
			if _, recorded := links[relative]; recorded {
				if info.Mode()&os.ModeSymlink == 0 {
					return fmt.Errorf("Node runtime link conflicts with %s", name)
				}
				return nil
			}
		}
		switch {
		case info.IsDir():
			return visit(name, info, "", nil)
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(filename)
			if err != nil {
				return err
			}
			link = filepath.ToSlash(link)
			if !validLink(name, link) {
				return fmt.Errorf("invalid remote runtime link %s", name)
			}
			return visit(name, info, link, nil)
		case info.Mode().IsRegular():
			file, err := os.Open(filename)
			if err != nil {
				return err
			}
			defer file.Close()
			return visit(name, info, "", file)
		default:
			return fmt.Errorf("invalid remote bundle entry %s", name)
		}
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
		catalog, err := plugins.Recommendations()
		if err != nil {
			return err
		}
		if err := entry(bundled, info); err != nil {
			return err
		}
		for _, recommendation := range catalog {
			filename := plugins.BundledPackage(dir, recommendation.ID)
			info, err := os.Lstat(filename)
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() || info.Size() == 0 {
				return fmt.Errorf("invalid bundled recommendation %s", recommendation.ID)
			}
			if err := entry(filename, info); err != nil {
				return err
			}
		}
	} else if !os.IsNotExist(err) {
		return errors.New("invalid bundled recommendations directory")
	}
	if err := filepath.Walk(node, func(filename string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return entry(filename, info)
	}); err != nil {
		return err
	}
	for _, relative := range slices.Sorted(maps.Keys(links)) {
		name, link := NodePath+"/"+relative, links[relative]
		if relative == "" || !filepath.IsLocal(filepath.FromSlash(relative)) || path.Clean(relative) != relative ||
			strings.ContainsAny(relative, ":\\\x00") || !validLink(name, link) {
			return fmt.Errorf("invalid remote runtime link %s", name)
		}
		if err := visit(name, nil, link, nil); err != nil {
			return err
		}
	}
	return nil
}
