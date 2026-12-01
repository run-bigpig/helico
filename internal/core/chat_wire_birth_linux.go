package core

import (
	"io/fs"
	"time"

	"golang.org/x/sys/unix"
)

func wireBirthTime(path string, info fs.FileInfo) int64 {
	var stat unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME, &stat); err == nil && stat.Mask&unix.STATX_BTIME != 0 {
		return time.Unix(stat.Btime.Sec, int64(stat.Btime.Nsec)).UnixMilli()
	}
	return info.ModTime().UnixMilli()
}
