//go:build windows

package utils

import (
	"os"
	"syscall"
)

// Windows has no FIFOs inside ordinary folders, so opening a file or a folder there never waits for a writer.
const (
	openWithoutBlocking = 0
	openOnlyAFolder     = ""
)

// A listing on Windows does not carry the number of names a file has; openedIsHardLinked checks it on open.
func isHardLinked(os.FileInfo) bool {
	return false
}

// openedIsHardLinked reports whether the opened file has more than one name, so it may be a file from outside the folder.
func openedIsHardLinked(file *os.File, _ os.FileInfo) bool {
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(file.Fd()), &info); err != nil {
		return true
	}
	return info.NumberOfLinks > 1
}
