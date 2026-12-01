//go:build !windows

package accounts

import "os"

func linkAccountEntry(source, target string, directory bool) error {
	return os.Symlink(source, target)
}
