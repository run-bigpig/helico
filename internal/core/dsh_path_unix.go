//go:build !windows

package core

import "path/filepath"

func dshExistingPath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}
