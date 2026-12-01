//go:build !linux

package main

import "errors"

func launchAppImage(_ []string) error {
	return errors.New("AppImage requires Linux")
}
