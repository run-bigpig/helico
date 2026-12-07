//go:build !windows

package main

import "os"

func publish(temporaryPath, outputPath string) error {
	return os.Link(temporaryPath, outputPath)
}
