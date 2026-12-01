//go:build !windows

package backend

import "syscall"

const previewNonblock = syscall.O_NONBLOCK
