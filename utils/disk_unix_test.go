//go:build linux || darwin

package utils

import (
	"syscall"
	"testing"
)

// On Linux ext4 keeps about 5% of the disk for root: free counts it, available to a user does not.
func TestDiskUsedPercentLeavesOutTheSpaceOnlyRootMayUse(t *testing.T) {
	// 800 of 1000 blocks used, 200 free, of which 100 only root may use: df shows 800/900, rounded up to 89%.
	stat := syscall.Statfs_t{Blocks: 1000, Bfree: 200, Bavail: 100}

	got, err := usedPercentOfStatfs(&stat)

	if err != nil || got != 89 {
		t.Errorf("usedPercentOfStatfs = %d, %v; want 89, as df shows", got, err)
	}
}
