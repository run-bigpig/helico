package system

import (
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

var assocQueryString = windows.NewLazySystemDLL("shlwapi.dll").NewProc("AssocQueryStringW")

func defaultBrowserID() string {
	const (
		assocIsProtocol     = 0x1000
		assocExecutable     = 2
		assocFriendlyApp    = 4
		assocMaxStringChars = 32768
	)
	if err := assocQueryString.Find(); err != nil {
		return ""
	}
	scheme, _ := windows.UTF16PtrFromString("https")
	result := make([]uint16, assocMaxStringChars)
	for _, kind := range []uintptr{assocFriendlyApp, assocExecutable} {
		size := uint32(len(result))
		status, _, _ := assocQueryString.Call(assocIsProtocol, kind, uintptr(unsafe.Pointer(scheme)), 0,
			uintptr(unsafe.Pointer(&result[0])), uintptr(unsafe.Pointer(&size)))
		if status != 0 || size == 0 || size > uint32(len(result)) {
			continue
		}
		name := windows.UTF16ToString(result[:size])
		if kind == assocExecutable {
			name = filepath.Base(name)
		}
		if browser := browserApplicationID(name); browser != "" {
			return browser
		}
	}
	return ""
}
