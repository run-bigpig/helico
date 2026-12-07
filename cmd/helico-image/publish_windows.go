package main

import "golang.org/x/sys/windows"

func publish(temporaryPath, outputPath string) error {
	from, err := windows.UTF16PtrFromString(temporaryPath)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(outputPath)
	if err != nil {
		return err
	}
	return windows.MoveFile(from, to)
}
