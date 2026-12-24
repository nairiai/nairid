//go:build linux || darwin

package utils

import (
	"fmt"
	"syscall"
)

// DiskUsedPercent returns how full the disk that holds path is. On macOS the volumes of one APFS container
// share its space, so this counts what all of them use, and df, which counts one volume, can show less.
func DiskUsedPercent(path string) (int, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, fmt.Errorf("failed to read how full the disk of %s is: %w", path, err)
	}
	return usedPercentOfStatfs(&stat)
}

// usedPercentOfStatfs reads statfs as df does: Bfree counts the blocks only root may use, Bavail leaves them out.
func usedPercentOfStatfs(stat *syscall.Statfs_t) (int, error) {
	return usedPercentOf(uint64(stat.Blocks), uint64(stat.Bfree), uint64(stat.Bavail))
}

// IsOwnMount says whether the folder at path is on another disk or volume than parent.
func IsOwnMount(parent, path string) bool {
	var parentStat, pathStat syscall.Stat_t
	if syscall.Stat(parent, &parentStat) != nil || syscall.Stat(path, &pathStat) != nil {
		return false
	}
	return parentStat.Dev != pathStat.Dev
}
