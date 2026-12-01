package update

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func LaunchWindowsInstaller(path string) error {
	installer := exec.Command(path, "/S", "--helico-relaunch")
	installer.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.DETACHED_PROCESS}
	if err := installer.Start(); err != nil {
		return err
	}
	_ = installer.Process.Release()
	return nil
}
