//go:build !windows

package core

import "syscall"

const nonblockingFile = syscall.O_NONBLOCK
