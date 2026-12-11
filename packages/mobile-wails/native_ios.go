//go:build ios && cgo

package main

/*
#cgo CFLAGS: -x objective-c -fobjc-arc -fmodules
#cgo LDFLAGS: -framework Photos -framework PhotosUI -framework ImageIO -framework UIKit -framework LocalAuthentication -framework AVFoundation -framework Security
#include <stdbool.h>
#include <stdlib.h>
bool helico_ios_call(const char *id, const char *command, const char *payload);
*/
import "C"

import (
	"os"
	"path/filepath"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func platformVault() secureVault { return application.IOS }

func platformDocuments() string {
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, "Documents")
	}
	return ""
}

func callPlatform(id, command, payload string) bool {
	requestID, action, input := C.CString(id), C.CString(command), C.CString(payload)
	defer C.free(unsafe.Pointer(requestID))
	defer C.free(unsafe.Pointer(action))
	defer C.free(unsafe.Pointer(input))
	return bool(C.helico_ios_call(requestID, action, input))
}

//export helicoIOSResult
func helicoIOSResult(id, payload *C.char) {
	nativeResult(C.GoString(id), C.GoString(payload))
}

//export helicoIOSEvent
func helicoIOSEvent(name, data *C.char) {
	nativeEvent(C.GoString(name), C.GoString(data))
}
