package utils

import "syscall"

// IsOwnMount says whether the folder at path is, or may be, a mount of its own under parent.
func IsOwnMount(parent, path string) bool {
	var parentStat, pathStat syscall.Stat_t
	if syscall.Stat(parent, &parentStat) != nil || syscall.Stat(path, &pathStat) != nil {
		return true
	}
	return parentStat.Dev != pathStat.Dev
}
