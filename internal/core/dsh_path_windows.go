package core

import (
	"io/fs"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func dshExistingPath(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if len(path) >= 248 && !strings.HasPrefix(path, `\\?\`) {
		if strings.HasPrefix(path, `\\`) {
			path = `\\?\UNC\` + path[2:]
		} else {
			path = `\\?\` + path
		}
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	// A handle follows both symlinks and junctions. Windows may report a
	// junction as an irregular file, which filepath.EvalSymlinks skips.
	handle, err := windows.CreateFile(name, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(handle)
	buffer := make([]uint16, 260)
	for {
		// Flags zero request a normalized DOS or UNC path.
		length, err := windows.GetFinalPathNameByHandle(handle, &buffer[0], uint32(len(buffer)), 0)
		if err != nil {
			return "", err
		}
		if length >= uint32(len(buffer)) {
			buffer = make([]uint16, length+1)
			continue
		}
		final := windows.UTF16ToString(buffer[:length])
		if strings.HasPrefix(final, `\\?\UNC\`) {
			return `\\` + final[len(`\\?\UNC\`):], nil
		}
		if path, ok := strings.CutPrefix(final, `\\?\`); ok && len(filepath.VolumeName(path)) == 2 && filepath.IsAbs(path) {
			return path, nil
		}
		return "", fs.ErrInvalid
	}
}
