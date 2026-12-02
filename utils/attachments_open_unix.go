//go:build !windows

package utils

import "syscall"

// A FIFO put in place of a checked file would otherwise block the open until something writes to it.
const openWithoutBlocking = syscall.O_NONBLOCK
