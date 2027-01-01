package utils

import (
	"os"
	"syscall"
	"time"
)

// savedAt is when the file last changed in any way, which also covers a move into its folder.
func savedAt(info os.FileInfo) time.Time {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return time.Unix(stat.Ctimespec.Unix())
	}
	return info.ModTime()
}
