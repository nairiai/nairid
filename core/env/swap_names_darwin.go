package env

import "golang.org/x/sys/unix"

// swapNamesOnDisk gives a the name b and b the name a in one step.
func swapNamesOnDisk(a, b string) error {
	return unix.RenamexNp(a, b, unix.RENAME_SWAP)
}
