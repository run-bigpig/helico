package main

import (
	"debug/buildinfo"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/w32"
	"golang.org/x/sys/windows"
)

func main() {
	directory := flag.String("directory", "", "limit shutdown to a test installation")
	checkDirectory := flag.String("check-install-directory", "", "check that a new installation directory is empty")
	prepare := flag.Bool("prepare", false, "mark a new installation directory before staging")
	remove := flag.String("remove-installation", "", "remove a registered Helico installation")
	activeVersion := flag.String("active-version", "", "registered version directory of the installation")
	registerImage := flag.String("register-image-cli", "", "publish the image CLI from this installation")
	imageCopyOnly := flag.Bool("image-copy-only", false, "leave PATH alone for isolated test installers")
	flag.Parse()
	if flag.NArg() != 0 || *directory != "" && !filepath.IsAbs(*directory) {
		log.Fatal("expected an absolute installation directory")
	}
	var err error
	switch {
	case *checkDirectory != "":
		err = checkInstallDirectory(*checkDirectory, *prepare)
	case *registerImage != "":
		err = registerImageCLI(*registerImage, *activeVersion, !*imageCopyOnly)
	case *remove != "":
		err = removeInstallation(*remove, *activeVersion)
	default:
		err = closeDesktops(*directory)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func closeDesktops(directory string) error {
	var session uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session); err != nil {
		return err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	var desktops map[uint32]windows.Handle
	defer func() {
		for _, process := range desktops {
			windows.CloseHandle(process)
		}
	}()
	posted := make(map[w32.HWND]struct{})
	visit := windows.NewCallback(func(handle, _ uintptr) uintptr {
		window := w32.HWND(handle)
		_, pid := w32.GetWindowThreadProcessId(window)
		if _, found := desktops[uint32(pid)]; !found {
			return 1
		}
		if _, sent := posted[window]; !sent && (w32.IsWindowVisible(window) || w32.GetClassName(window) == "WailsWebviewWindow") {
			if w32.PostMessage(window, w32.WM_CLOSE, 0, 0) {
				posted[window] = struct{}{}
			}
		}
		return 1
	})
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if len(desktops) == 0 {
			desktops, err = runningProcesses(session, user.User.Sid, directory, true)
			if err != nil || len(desktops) == 0 {
				return err
			}
			clear(posted)
		}
		if !w32.EnumWindows(visit, 0) {
			return errors.New("could not enumerate desktop windows")
		}
		for pid, process := range desktops {
			state, err := windows.WaitForSingleObject(process, 0)
			if err != nil {
				return err
			}
			if state == windows.WAIT_OBJECT_0 {
				windows.CloseHandle(process)
				delete(desktops, pid)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return stopProcesses(desktops)
}

func stopProcesses(processes map[uint32]windows.Handle) error {
	for pid, process := range processes {
		if err := terminateProcess(pid, process); err != nil {
			return fmt.Errorf("stop Helico process %d: %w", pid, err)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for pid, process := range processes {
		wait := uint32(max(0, time.Until(deadline).Milliseconds()))
		state, err := windows.WaitForSingleObject(process, wait)
		if err != nil {
			return fmt.Errorf("wait for Helico process %d: %w", pid, err)
		}
		if state != windows.WAIT_OBJECT_0 {
			return fmt.Errorf("Helico process %d did not exit after termination", pid)
		}
	}
	return nil
}

func terminateProcess(pid uint32, process windows.Handle) error {
	state, err := windows.WaitForSingleObject(process, 0)
	if err != nil || state == windows.WAIT_OBJECT_0 {
		return err
	}
	target, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err == nil {
		defer windows.CloseHandle(target)
		// Check that the terminate handle still refers to the process we inspected.
		var originalStart, targetStart, exit, kernel, user windows.Filetime
		err = windows.GetProcessTimes(process, &originalStart, &exit, &kernel, &user)
		if err == nil {
			err = windows.GetProcessTimes(target, &targetStart, &exit, &kernel, &user)
		}
		if err == nil {
			if originalStart != targetStart {
				return errors.New("the process changed before it could be stopped")
			}
			err = windows.TerminateProcess(target, 1)
		}
	}
	if err != nil {
		if state, _ := windows.WaitForSingleObject(process, 0); state == windows.WAIT_OBJECT_0 {
			return nil
		}
	}
	return err
}

func runningProcesses(session uint32, user *windows.SID, directory string, desktopOnly bool) (map[uint32]windows.Handle, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	processes := make(map[uint32]windows.Handle)
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		name := strings.ToLower(windows.UTF16ToString(entry.ExeFile[:]))
		if desktopOnly {
			if name != "helico.exe" {
				continue
			}
		} else if !bundledProgram(name) {
			continue
		}
		pid := entry.ProcessID
		var processSession uint32
		if windows.ProcessIdToSessionId(pid, &processSession) != nil || processSession != session {
			continue
		}
		process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) || errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			continue
		}
		if err != nil {
			return processes, fmt.Errorf("check running process %d: %w", pid, err)
		}
		if state, _ := windows.WaitForSingleObject(process, 0); state == windows.WAIT_OBJECT_0 {
			windows.CloseHandle(process)
			continue
		}
		match, err := matchesProcess(process, user, directory, desktopOnly)
		if match && err == nil {
			processes[pid] = process
			continue
		}
		state, _ := windows.WaitForSingleObject(process, 0)
		windows.CloseHandle(process)
		if err != nil && state != windows.WAIT_OBJECT_0 && !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return processes, fmt.Errorf("identify running process %d: %w", pid, err)
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return processes, err
	}
	return processes, nil
}

func bundledProgram(name string) bool {
	switch name {
	case "helico.exe", "helico-core.exe", "helico-daemon.exe", "helico-helper.exe", "helico-channel-gateway.exe", "helico-gateway.exe", "helico-mcp.exe", "helico-image.exe", "node.exe":
		return true
	default:
		return false
	}
}

func matchesProcess(process windows.Handle, user *windows.SID, directory string, desktopOnly bool) (bool, error) {
	var pathBuffer [32768]uint16
	size := uint32(len(pathBuffer))
	if err := windows.QueryFullProcessImageName(process, 0, &pathBuffer[0], &size); err != nil {
		return false, err
	}
	path := windows.UTF16ToString(pathBuffer[:size])
	if directory != "" {
		relative, err := filepath.Rel(directory, path)
		if err != nil || !filepath.IsLocal(relative) {
			return false, nil
		}
	}
	if desktopOnly {
		if !strings.EqualFold(filepath.Base(path), "helico.exe") {
			return false, nil
		}
		info, err := buildinfo.ReadFile(path)
		if err != nil || info.Path != "helico" || info.Main.Path != "helico" {
			return false, nil
		}
	}
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return false, err
	}
	defer token.Close()
	owner, err := token.GetTokenUser()
	if err != nil {
		return false, err
	}
	return owner.User.Sid.Equals(user), nil
}

func checkInstallPath(path string) error {
	if !filepath.IsAbs(path) || filepath.Dir(path) == path {
		return fmt.Errorf("invalid installation directory %q", path)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attributes, err := windows.GetFileAttributes(name)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return nil
	}
	if err != nil {
		return err
	}
	if attributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("expected a regular installation directory at %q", path)
	}
	return nil
}

func checkInstallDirectory(directory string, prepare bool) error {
	directory = filepath.Clean(directory)
	if err := checkInstallPath(directory); err != nil {
		return err
	}
	entries, err := os.ReadDir(directory)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	const markerContents = "Helico installation\n"
	marker := filepath.Join(directory, ".helico-installation")
	if len(entries) != 0 {
		if info, err := os.Lstat(marker); err == nil && info.Mode().IsRegular() && info.Size() == int64(len(markerContents)) {
			if content, err := os.ReadFile(marker); err == nil && string(content) == markerContents {
				return nil
			}
		}
		return fmt.Errorf("installation directory %q is not empty", directory)
	}
	if !prepare {
		return nil
	}
	if err := os.MkdirAll(directory, 0755); err != nil {
		return err
	}
	return os.WriteFile(marker, []byte(markerContents), 0644)
}

func removeInstallation(directory, activeVersion string) error {
	directory = filepath.Clean(directory)
	if err := checkInstallPath(directory); err != nil {
		return err
	}
	versions := filepath.Join(directory, "versions")
	if !filepath.IsAbs(activeVersion) || !strings.EqualFold(filepath.Dir(filepath.Clean(activeVersion)), versions) {
		return errors.New("the registered version is outside the installation directory")
	}
	if err := closeDesktops(directory); err != nil {
		return err
	}
	var session uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session); err != nil {
		return err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	processes, err := runningProcesses(session, user.User.Sid, directory, false)
	defer func() {
		for _, process := range processes {
			windows.CloseHandle(process)
		}
	}()
	if err != nil {
		return err
	}
	if err := stopProcesses(processes); err != nil {
		return err
	}
	root, err := os.OpenRoot(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	if err := unregisterImageCLI(directory); err != nil {
		log.Printf("Remove image CLI from PATH: %v", err)
	}
	var failures []error
	for _, entry := range entries {
		if err := root.RemoveAll(entry.Name()); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
