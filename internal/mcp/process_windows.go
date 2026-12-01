package mcp

import (
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type processScope struct {
	cmd      *exec.Cmd
	mu       sync.Mutex
	job      windows.Handle
	assigned bool
}

func prepareProcess(cmd *exec.Cmd) (*processScope, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		_ = windows.CloseHandle(job)
		return nil, err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	// Assign the process to the job before it can start any children.
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED
	scope := &processScope{cmd: cmd, job: job}
	if cmd.Cancel != nil {
		cmd.Cancel = scope.terminate
	}
	return scope, nil
}

func (scope *processScope) started() error {
	scope.mu.Lock()
	defer scope.mu.Unlock()
	pid := uint32(scope.cmd.Process.Pid)
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	if err := windows.AssignProcessToJobObject(scope.job, process); err != nil {
		return err
	}
	scope.assigned = true
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if err != nil {
			return err
		}
		defer windows.CloseHandle(thread)
		_, err = windows.ResumeThread(thread)
		return err
	}
	if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return errors.New("could not find the suspended process thread")
	}
	return err
}

func (scope *processScope) terminate() error {
	scope.mu.Lock()
	defer scope.mu.Unlock()
	if scope.job == 0 || scope.cmd.Process == nil {
		return os.ErrProcessDone
	}
	if !scope.assigned {
		return scope.cmd.Process.Kill()
	}
	return windows.TerminateJobObject(scope.job, 1)
}

func (scope *processScope) kill() { _ = scope.terminate() }

func (scope *processScope) close() {
	scope.mu.Lock()
	defer scope.mu.Unlock()
	if scope.job != 0 {
		_ = windows.CloseHandle(scope.job)
		scope.job = 0
	}
}
