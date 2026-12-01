package system

import (
	"context"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

func systemDownloadsDirectory() string {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	path, _ := exec.CommandContext(ctx, "xdg-user-dir", "DOWNLOAD").Output()
	return strings.TrimSpace(string(path))
}

func openFile(path string) error {
	command := exec.Command("xdg-open", path)
	if err := command.Start(); err != nil {
		return err
	}
	go command.Wait()
	return nil
}

func revealFile(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := dbus.ConnectSessionBus(dbus.WithContext(ctx))
	if err == nil {
		defer conn.Close()
		file := (&url.URL{Scheme: "file", Path: path}).String()
		manager := conn.Object("org.freedesktop.FileManager1", "/org/freedesktop/FileManager1")
		if err := manager.CallWithContext(ctx, "org.freedesktop.FileManager1.ShowItems", 0, []string{file}, "").Err; err == nil {
			return nil
		}
	}
	return openFile(filepath.Dir(path))
}
