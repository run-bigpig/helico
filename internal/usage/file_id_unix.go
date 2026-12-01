//go:build !windows

package usage

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

func usageFileID(_ *os.File, info fs.FileInfo) string {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%d/%d", stat.Dev, stat.Ino)
}
