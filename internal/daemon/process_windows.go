package daemon

import (
	"errors"
	"log"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func setProcessGroup(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// An app-server can leave children using the checkout after its own process exits. On an explicit
// stop, the daemon waits for the job's processes before publishing the session's exit event.
func stdioProcessGroup(process *os.Process) (func(bool) error, func()) {
	fallback := func(force bool) error { return stopGroup(process, force, false) }
	job, err := newProcessJob(process.Pid)
	if err != nil {
		if !errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			log.Printf("track child process group %d: %v", process.Pid, err)
		}
		return fallback, func() {}
	}
	var mu sync.Mutex
	var stopping bool
	var processes []windows.Handle
	stop := func(force bool) error {
		mu.Lock()
		defer mu.Unlock()
		if stopping {
			return nil
		}
		if job == 0 {
			return fallback(force)
		}
		handles, err := jobProcesses(job)
		if err != nil {
			log.Printf("list child processes for %d: %v", process.Pid, err)
		}
		if err := windows.TerminateJobObject(job, 1); err != nil {
			for _, handle := range handles {
				_ = windows.CloseHandle(handle)
			}
			return err
		}
		processes, stopping = handles, true
		return nil
	}
	release := func() {
		mu.Lock()
		finishedJob, stopped := job, stopping
		job = 0
		mu.Unlock()
		defer windows.CloseHandle(finishedJob)
		if stopped {
			defer func() {
				for _, handle := range processes {
					_ = windows.CloseHandle(handle)
				}
			}()
			if err := waitForProcessJob(finishedJob, processes); err != nil {
				log.Printf("wait for child processes of %d: %v", process.Pid, err)
			}
		}
	}
	return stop, release
}

func newProcessJob(pid int) (windows.Handle, error) {
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(process)
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	if err := windows.AssignProcessToJobObject(job, process); err != nil {
		windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

func jobProcesses(job windows.Handle) ([]windows.Handle, error) {
	const headerWords = 8 / int(unsafe.Sizeof(uintptr(0)))
	entries := make([]uintptr, headerWords+16)
	for {
		header := (*struct{ Assigned, Count uint32 })(unsafe.Pointer(&entries[0]))
		err := windows.QueryInformationJobObject(job, windows.JobObjectBasicProcessIdList,
			uintptr(unsafe.Pointer(&entries[0])), uint32(uintptr(len(entries))*unsafe.Sizeof(uintptr(0))), nil)
		if errors.Is(err, windows.ERROR_MORE_DATA) {
			entries = make([]uintptr, max(len(entries)*2, headerWords+int(header.Assigned)))
			continue
		}
		if err != nil {
			return nil, err
		}
		handles := make([]windows.Handle, 0, header.Count)
		for _, pid := range entries[headerWords : headerWords+int(header.Count)] {
			if handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid)); err == nil {
				handles = append(handles, handle)
			}
		}
		return handles, nil
	}
}

func waitForProcessJob(job windows.Handle, processes []windows.Handle) error {
	timeout := errors.New("Agent child processes did not exit")
	deadline := time.Now().Add(10 * time.Second)
	for _, process := range processes {
		remaining := max(0, time.Until(deadline).Milliseconds())
		state, err := windows.WaitForSingleObject(process, uint32(remaining))
		if err != nil {
			return err
		}
		if state != windows.WAIT_OBJECT_0 {
			return timeout
		}
	}
	var accounting struct {
		TotalUserTime, TotalKernelTime, PeriodUserTime, PeriodKernelTime               int64
		TotalPageFaultCount, TotalProcesses, ActiveProcesses, TotalTerminatedProcesses uint32
	}
	for {
		err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation,
			uintptr(unsafe.Pointer(&accounting)), uint32(unsafe.Sizeof(accounting)), nil)
		if err != nil || accounting.ActiveProcesses == 0 {
			return err
		}
		if time.Now().After(deadline) {
			return timeout
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func stopGroup(process *os.Process, _, _ bool) error {
	err := process.Kill()
	// On Windows, os/exec releases the process handle after Wait. A stop
	// can reach that handle before the daemon publishes the exit event.
	if errors.Is(err, syscall.EINVAL) {
		return nil
	}
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		// TerminateProcess also returns access denied when a process has
		// already exited. Check its state before treating that as a denial.
		handle, openErr := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(process.Pid))
		if errors.Is(openErr, windows.ERROR_INVALID_PARAMETER) {
			return nil
		}
		if openErr == nil {
			defer windows.CloseHandle(handle)
			if state, waitErr := windows.WaitForSingleObject(handle, 1000); waitErr == nil && state == windows.WAIT_OBJECT_0 {
				return nil
			}
		}
	}
	return ignoreProcessExit(err)
}

func exitStatus(state *os.ProcessState) int {
	if state == nil {
		return 1
	}
	return state.ExitCode()
}
