package system

import (
	"context"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func systemDownloadsDirectory() string {
	path, _ := windows.KnownFolderPath(windows.FOLDERID_Downloads, windows.KF_FLAG_DEFAULT)
	return path
}

func openFile(path string) error {
	file, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, nil, file, nil, nil, windows.SW_SHOWNORMAL)
}

func revealFile(_ context.Context, path string) error {
	command := exec.Command("explorer.exe")
	command.SysProcAttr = &syscall.SysProcAttr{CmdLine: `explorer.exe /select,"` + path + `"`}
	if err := command.Start(); err != nil {
		return err
	}
	go command.Wait()
	return nil
}
