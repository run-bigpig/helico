//go:build windows

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"

	"helico/internal/protocol"
)

func setAppIdentity() {
	id, err := windows.UTF16PtrFromString(protocol.DesktopID)
	if err == nil {
		_, _, _ = windows.NewLazySystemDLL("shell32.dll").NewProc("SetCurrentProcessExplicitAppUserModelID").Call(uintptr(unsafe.Pointer(id)))
	}
}
