//go:build !windows

package utils

import (
	"os"
	"syscall"
)

// A FIFO put in place of a checked file would otherwise block the open until something writes to it.
const openWithoutBlocking = syscall.O_NONBLOCK

// Opening "folder/." fails at once when folder is not a folder, so a FIFO in its place does not block the open.
const openOnlyAFolder = "/."

// isHardLinked reports whether the file has more than one name, so it may be a file from outside the folder.
func isHardLinked(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return !ok || stat.Nlink > 1
}

func openedIsHardLinked(_ *os.File, opened os.FileInfo) bool {
	return isHardLinked(opened)
}
