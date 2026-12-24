package utils

import "golang.org/x/sys/unix"

// IsOwnMount says whether the folder at path is, or may be, a mount of its own under parent. It compares mounts and
// not disks, because two volumes can be on one disk. Linux before 5.8 does not tell, which counts as may be.
func IsOwnMount(parent, path string) bool {
	parentMount, parentKnown := mountID(parent)
	pathMount, pathKnown := mountID(path)
	return !parentKnown || !pathKnown || parentMount != pathMount
}

func mountID(path string) (id uint64, known bool) {
	var stat unix.Statx_t
	err := unix.Statx(unix.AT_FDCWD, path, 0, unix.STATX_MNT_ID, &stat)
	return stat.Mnt_id, err == nil && stat.Mask&unix.STATX_MNT_ID != 0
}
