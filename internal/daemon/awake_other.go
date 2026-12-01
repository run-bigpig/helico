//go:build !linux && !darwin && !windows

package daemon

import (
	"fmt"
	"runtime"
)

func startAwakeAssertion() (*awakeAssertion, error) {
	return nil, fmt.Errorf("unsupported platform: %s", runtime.GOOS)
}
