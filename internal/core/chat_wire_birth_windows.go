package core

import (
	"io/fs"
	"syscall"
	"time"
)

func wireBirthTime(_ string, info fs.FileInfo) int64 {
	if stat, ok := info.Sys().(*syscall.Win32FileAttributeData); ok && stat.CreationTime != (syscall.Filetime{}) {
		return stat.CreationTime.Nanoseconds() / int64(time.Millisecond)
	}
	return info.ModTime().UnixMilli()
}
