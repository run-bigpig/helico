// Package cli discovers installed Agent programs and probes their versions.
package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Executable reports whether path is a regular file that can be launched.
func Executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0111 != 0)
}

// Find searches the supplied directories in order for a CLI.
func Find(command string, paths []string) string {
	extensions := []string{""}
	if runtime.GOOS == "windows" {
		extensions = []string{".exe", ".cmd", ".bat", ".ps1"}
	}
	for _, dir := range paths {
		for _, extension := range extensions {
			if path := filepath.Join(dir, command+extension); Executable(path) {
				return path
			}
		}
	}
	return ""
}

// NodeModules locates the installed packages for an npm launcher.
func NodeModules(path string) string {
	dir := filepath.Dir(path)
	if strings.EqualFold(filepath.Base(dir), ".bin") {
		return filepath.Dir(dir)
	}
	return filepath.Join(dir, "node_modules")
}

// ExternalNode resolves a Windows vendor shim to its installed Node and entry script.
func ExternalNode(launcher string, paths []string, packageEntry string) (string, []string) {
	absolute, err := filepath.Abs(launcher)
	if err != nil || launcher == "" {
		return "", nil
	}
	if runtime.GOOS != "windows" || strings.EqualFold(filepath.Ext(launcher), ".exe") {
		return absolute, nil
	}
	entry := filepath.Join(NodeModules(absolute), packageEntry)
	if !Executable(entry) {
		return "", nil
	}
	// The vendor CLI uses its own installed Node, separate from the Node MCP runtime.
	for _, dir := range append([]string{filepath.Dir(absolute)}, paths...) {
		if node := filepath.Join(dir, "node.exe"); filepath.IsAbs(dir) && Executable(node) {
			return node, []string{entry}
		}
	}
	return "", nil
}
