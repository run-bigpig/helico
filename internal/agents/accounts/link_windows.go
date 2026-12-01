package accounts

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

func linkAccountEntry(source, target string, directory bool) error {
	if !directory {
		err := os.Symlink(source, target)
		if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) || errors.Is(err, os.ErrPermission) {
			return nil
		}
		return err
	}
	// Junctions share directory history on Windows without Developer Mode.
	substitute := `\??\` + source
	if strings.HasPrefix(source, `\\?\`) {
		substitute = `\??\` + source[4:]
	} else if strings.HasPrefix(source, `\\`) {
		substitute = `\??\UNC\` + source[2:]
	}
	encodedTarget, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	sub, err := windows.UTF16FromString(substitute)
	if err != nil {
		return err
	}
	printName, err := windows.UTF16FromString(source)
	if err != nil {
		return err
	}
	size := 16 + 2*(len(sub)+len(printName))
	if size > windows.MAXIMUM_REPARSE_DATA_BUFFER_SIZE {
		return fmt.Errorf("account junction path exceeds reparse point capacity")
	}
	data := make([]byte, size)
	binary.LittleEndian.PutUint32(data, windows.IO_REPARSE_TAG_MOUNT_POINT)
	binary.LittleEndian.PutUint16(data[4:], uint16(size-8))
	binary.LittleEndian.PutUint16(data[10:], uint16(2*(len(sub)-1)))
	binary.LittleEndian.PutUint16(data[12:], uint16(2*len(sub)))
	binary.LittleEndian.PutUint16(data[14:], uint16(2*(len(printName)-1)))
	for index, value := range append(sub, printName...) {
		binary.LittleEndian.PutUint16(data[16+2*index:], value)
	}
	if err := os.Mkdir(target, 0700); err != nil {
		return err
	}
	err = setAccountJunction(encodedTarget, data)
	if err != nil {
		_ = os.Remove(target)
	}
	return err
}

func setAccountJunction(target *uint16, data []byte) error {
	handle, err := windows.CreateFile(target, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	var returned uint32
	return windows.DeviceIoControl(handle, windows.FSCTL_SET_REPARSE_POINT, &data[0], uint32(len(data)), nil, 0, &returned, nil)
}
