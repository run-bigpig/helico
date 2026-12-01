package protocol

import (
	"path/filepath"
	"runtime"
	"strings"
)

// ResourceDirectory locates data installed with a desktop or backend executable.
func ResourceDirectory(executableDir string) string {
	contents := filepath.Dir(executableDir)
	if runtime.GOOS == "darwin" && filepath.Base(executableDir) == "MacOS" &&
		filepath.Base(contents) == "Contents" && strings.HasSuffix(filepath.Dir(contents), ".app") {
		return filepath.Join(contents, "Resources")
	}
	return executableDir
}
