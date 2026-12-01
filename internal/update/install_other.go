//go:build !windows

package update

import "errors"

func LaunchWindowsInstaller(_ string) error { return errors.New("Windows installer requires Windows") }
