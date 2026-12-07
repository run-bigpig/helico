package backend

import (
	"math"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"

	"helico/internal/protocol"
)

// A repair can install a fresh copy with the same release version.
func installedCoreBundleMatch() func(protocol.CoreEndpoint) bool {
	expected, err := CompanionPath("helico-core")
	if err != nil {
		return nil
	}
	return func(endpoint protocol.CoreEndpoint) bool {
		if endpoint.PID <= 0 || uint64(endpoint.PID) > math.MaxUint32 {
			return false
		}
		process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(endpoint.PID))
		if err != nil {
			return false
		}
		defer windows.CloseHandle(process)
		var pathBuffer [32768]uint16
		size := uint32(len(pathBuffer))
		if err := windows.QueryFullProcessImageName(process, 0, &pathBuffer[0], &size); err != nil {
			return false
		}
		actual := windows.UTF16ToString(pathBuffer[:size])
		if strings.EqualFold(filepath.Clean(actual), filepath.Clean(expected)) {
			return true
		}
		actualFile, err := os.Stat(actual)
		if err != nil {
			return false
		}
		expectedFile, err := os.Stat(expected)
		return err == nil && os.SameFile(actualFile, expectedFile)
	}
}
