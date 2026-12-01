package daemon

import (
	"fmt"
	"runtime"
	"sync"
	"time"
)

type AwakeStatus struct {
	Active    bool    `json:"active"`
	Supported bool    `json:"supported"`
	Problem   *string `json:"problem"`
}

type awakeAssertion struct {
	release func()
	done    <-chan error
}

// An assertion expires when the core stops renewing its lease.
type awakeLease struct {
	mu        sync.Mutex
	deadline  time.Time
	retryAt   time.Time
	timer     *time.Timer
	assertion *awakeAssertion
	problem   *string
	closed    bool
}

const awakeRetry = 30 * time.Second

func (a *awakeLease) set(active bool, duration time.Duration) AwakeStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	if active && !a.closed {
		a.deadline = time.Now().Add(duration)
	} else {
		a.deadline = time.Time{}
	}
	a.advanceLocked()
	return a.statusLocked()
}

func (a *awakeLease) status() AwakeStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.statusLocked()
}

func (a *awakeLease) statusLocked() AwakeStatus {
	switch runtime.GOOS {
	case "linux", "darwin", "windows":
		return AwakeStatus{Active: a.assertion != nil, Supported: true, Problem: a.problem}
	default:
		return AwakeStatus{Problem: new("unsupported platform: " + runtime.GOOS)}
	}
}

func (a *awakeLease) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	a.deadline = time.Time{}
	a.advanceLocked()
}

func (a *awakeLease) advanceLocked() {
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
	now := time.Now()
	if !now.Before(a.deadline) {
		if assertion := a.assertion; assertion != nil {
			a.assertion = nil
			assertion.release()
		}
		a.retryAt = time.Time{}
		return
	}
	if !a.statusLocked().Supported {
		return
	}
	if a.assertion == nil && !now.Before(a.retryAt) {
		assertion, err := startAwakeAssertion()
		if err != nil {
			a.problem = new(err.Error())
			a.retryAt = now.Add(awakeRetry)
		} else {
			a.assertion, a.problem = assertion, nil
			if assertion.done != nil {
				go a.wait(assertion)
			}
		}
	}
	next := a.deadline
	if a.assertion == nil && a.retryAt.Before(next) {
		next = a.retryAt
	}
	a.timer = time.AfterFunc(time.Until(next), func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.advanceLocked()
	})
}

func (a *awakeLease) wait(assertion *awakeAssertion) {
	err := <-assertion.done
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.assertion != assertion {
		return
	}
	a.assertion = nil
	a.problem = new("awake assertion exited (0)")
	if err != nil {
		a.problem = new(fmt.Sprintf("awake assertion exited (%v)", err))
	}
	a.retryAt = time.Now().Add(awakeRetry)
	a.advanceLocked()
}
