package daemon

import (
	"fmt"
	"runtime"

	"golang.org/x/sys/windows"
)

var setThreadExecutionState = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadExecutionState")

func startAwakeAssertion() (*awakeAssertion, error) {
	const continuous = 0x80000000
	const systemRequired = 0x00000001
	ready := make(chan error, 1)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		// The thread owns the assertion. If clearing it fails, terminate the thread.
		result, _, err := setThreadExecutionState.Call(continuous | systemRequired)
		if result == 0 {
			runtime.UnlockOSThread()
			ready <- fmt.Errorf("SetThreadExecutionState: %w", err)
			return
		}
		ready <- nil
		<-stop
		result, _, _ = setThreadExecutionState.Call(continuous)
		if result != 0 {
			runtime.UnlockOSThread()
		}
		close(done)
	}()
	if err := <-ready; err != nil {
		return nil, err
	}
	return &awakeAssertion{release: func() {
		close(stop)
		<-done
	}}, nil
}
