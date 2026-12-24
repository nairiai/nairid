//go:build windows

package utils

import (
	"fmt"
	"syscall"
	"unsafe"
)

var getDiskFreeSpaceEx = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")

// DiskUsedPercent returns how full the disk that holds path is.
func DiskUsedPercent(path string) (int, error) {
	if err := getDiskFreeSpaceEx.Find(); err != nil {
		return 0, fmt.Errorf("failed to read how full the disk of %s is: %w", path, err)
	}
	pathPtr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, fmt.Errorf("failed to read how full the disk of %s is: %w", path, err)
	}
	var availableToUser, total, free uint64
	succeeded, _, callErr := getDiskFreeSpaceEx.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(unsafe.Pointer(&availableToUser)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&free)),
	)
	if succeeded == 0 {
		return 0, fmt.Errorf("failed to read how full the disk of %s is: %w", path, callErr)
	}
	return usedPercentOf(total, free, availableToUser)
}

// IsOwnMount says whether the folder at path is on another disk or volume than parent. Windows shows a volume mounted
// in a folder as a link, which its callers look for themselves.
func IsOwnMount(_, _ string) bool {
	return false
}
