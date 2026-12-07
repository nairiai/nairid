//go:build !linux && !darwin && !windows

package utils

import "errors"

// DiskUsedPercent cannot ask this system, so a disk check never holds work back here.
func DiskUsedPercent(path string) (int, error) {
	return 0, errors.New("this system cannot say how full a disk is")
}
