package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"helico/internal/fileops"
)

const imagePathReceipt = ".helico-image-path"

func registerImageCLI(directory, activeVersion string, managePath bool) error {
	directory, activeVersion = filepath.Clean(directory), filepath.Clean(activeVersion)
	if !filepath.IsAbs(activeVersion) || !strings.EqualFold(filepath.Dir(activeVersion), filepath.Join(directory, "versions")) {
		return errors.New("the registered version is outside the installation directory")
	}
	bin := filepath.Join(directory, "cli")
	if err := checkInstallPath(bin); err != nil {
		return err
	}
	if err := os.MkdirAll(bin, 0755); err != nil {
		return err
	}
	input, err := os.Open(filepath.Join(activeVersion, "helico-image.exe"))
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.CreateTemp(bin, ".helico-image-*.exe")
	if err != nil {
		return err
	}
	defer os.Remove(output.Name())
	_, err = io.Copy(output, input)
	if err := errors.Join(err, output.Close()); err != nil {
		return err
	}
	if err := fileops.Rename(context.Background(), output.Name(), filepath.Join(bin, "helico-image.exe")); err != nil {
		return err
	}
	if !managePath {
		return nil
	}
	return setImagePath(directory, bin, true)
}

func unregisterImageCLI(directory string) error {
	bin := filepath.Join(directory, "cli")
	receipt, err := os.ReadFile(filepath.Join(directory, imagePathReceipt))
	if errors.Is(err, os.ErrNotExist) || err == nil && string(receipt) != bin {
		return nil
	}
	if err != nil {
		return err
	}
	return setImagePath(directory, bin, false)
}

func setImagePath(directory, bin string, install bool) error {
	key, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	raw, kind, err := key.GetStringValue("Path")
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	var entries []string
	if raw != "" {
		entries = strings.Split(raw, ";")
	}
	index := slices.IndexFunc(entries, func(entry string) bool {
		return strings.EqualFold(filepath.Clean(strings.Trim(strings.TrimSpace(entry), "\"")), bin)
	})
	switch {
	case install && index < 0:
		if strings.ContainsAny(bin, ";%") {
			return errors.New("the image CLI directory cannot be added to PATH")
		}
		entries = append(entries, bin)
		if len(windows.StringToUTF16(strings.Join(entries, ";"))) > 32767 {
			return errors.New("the user PATH is too long to register the image CLI")
		}
		if err := os.WriteFile(filepath.Join(directory, imagePathReceipt), []byte(bin), 0600); err != nil {
			return err
		}
	case !install && index >= 0:
		entries = slices.Delete(entries, index, index+1)
	default:
		return nil
	}
	path := strings.Join(entries, ";")
	if kind == registry.EXPAND_SZ {
		err = key.SetExpandStringValue("Path", path)
	} else {
		err = key.SetStringValue("Path", path)
	}
	if err != nil {
		return fmt.Errorf("update user PATH: %w", err)
	}
	environment := windows.StringToUTF16Ptr("Environment")
	send := windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW")
	send.Call(0xffff, 0x001a, 0, uintptr(unsafe.Pointer(environment)), 0x0002, 1000, 0)
	return nil
}
