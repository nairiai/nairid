package utils

import "errors"

// DiskAlmostFullPercent is how full a disk may be before nairid makes no new folders on it.
const DiskAlmostFullPercent = 95

// usedPercentOf is the used part of the space a normal user can have, rounded up: df's Use% on Linux.
// The space only root may use is left out, so 100 means a normal user can write nothing more.
func usedPercentOf(total, free, availableToUser uint64) (int, error) {
	used := total - min(free, total)
	usable := used + availableToUser
	if usable == 0 {
		return 0, errors.New("the disk reports no size")
	}
	return int((used*100 + usable - 1) / usable), nil
}
