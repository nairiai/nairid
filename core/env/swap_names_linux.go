package env

import "golang.org/x/sys/unix"

// swapNamesOnDisk gives a the name b and b the name a in one step.
func swapNamesOnDisk(a, b string) error {
	return unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE)
}
