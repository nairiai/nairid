//go:build !windows

package env

import "syscall"

// A FIFO put in place of a checked folder would otherwise block the open until something writes to it.
const openWithoutBlocking = syscall.O_NONBLOCK
