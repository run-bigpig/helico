//go:build android && cgo

package main

/*
#include <stdbool.h>
#include <stdlib.h>
bool helico_android_call(const char *id, const char *command, const char *payload);
*/
import "C"

import (
	"context"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func platformVault() secureVault { return application.Android }
func platformDocuments() string  { return application.Android.StoragePath() }

func (mobilePlatform) androidUpdateInfo(ctx context.Context) (androidUpdateDevice, error) {
	var device androidUpdateDevice
	err := requestNative(ctx, "updateInfo", nil, &device)
	return device, err
}

func (mobilePlatform) installAndroidUpdate(ctx context.Context, version, checksum string) (string, error) {
	var status string
	err := requestNative(ctx, "installUpdate", map[string]string{"version": version, "sha256": checksum}, &status)
	return status, err
}

func callPlatform(id, command, payload string) bool {
	requestID, action, input := C.CString(id), C.CString(command), C.CString(payload)
	defer C.free(unsafe.Pointer(requestID))
	defer C.free(unsafe.Pointer(action))
	defer C.free(unsafe.Pointer(input))
	return bool(C.helico_android_call(requestID, action, input))
}

//export helicoAndroidResult
func helicoAndroidResult(id, payload *C.char) {
	nativeResult(C.GoString(id), C.GoString(payload))
}

//export helicoAndroidEvent
func helicoAndroidEvent(name, data *C.char) {
	nativeEvent(C.GoString(name), C.GoString(data))
}
