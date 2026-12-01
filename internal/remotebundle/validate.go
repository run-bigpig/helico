package remotebundle

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"helico/internal/protocol"
)

// ValidateArchive checks the backend programs and the paths extracted on a Linux target.
func ValidateArchive(name string) error {
	file, err := os.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	compressed, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer compressed.Close()
	archive := tar.NewReader(compressed)
	const legacyNode = "mcp-runtime/node-v" + protocol.MCPNodeVersion + "/"
	executables := map[string]bool{}
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		entry := path.Clean(header.Name)
		if path.IsAbs(entry) || entry == ".." || strings.HasPrefix(entry, "../") ||
			strings.ContainsAny(entry, "\\\x00") {
			return fmt.Errorf("invalid archive path %q", header.Name)
		}
		switch header.Typeflag {
		case tar.TypeDir:
		case tar.TypeReg:
			if header.Size > 0 && header.Mode&0100 != 0 {
				executables[entry] = true
			}
		case tar.TypeSymlink:
			link := path.Clean(path.Join(path.Dir(entry), header.Linkname))
			if path.IsAbs(header.Linkname) || !strings.HasPrefix(entry, legacyNode) || !strings.HasPrefix(link, legacyNode) {
				return fmt.Errorf("invalid archive link %q", header.Name)
			}
		default:
			return fmt.Errorf("unsupported archive entry %q", header.Name)
		}
	}
	if _, err := io.Copy(io.Discard, compressed); err != nil {
		return err
	}
	for _, entry := range programs {
		if !executables[entry] {
			return fmt.Errorf("%s: missing remote executable %s", name, entry)
		}
	}
	return nil
}
