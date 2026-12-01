package core

import (
	"io/fs"
	"syscall"
	"time"
)

func wireBirthTime(_ string, info fs.FileInfo) int64 {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Birthtimespec.Sec != 0 {
		return time.Unix(stat.Birthtimespec.Sec, stat.Birthtimespec.Nsec).UnixMilli()
	}
	return info.ModTime().UnixMilli()
}
