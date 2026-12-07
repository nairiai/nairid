package utils

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestUsedPercentOfIsWhatDfShows(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		total, free, availableToUser uint64
		want                         int
	}{
		{name: "empty", total: 100, free: 100, availableToUser: 100, want: 0},
		{name: "exactly 95", total: 100, free: 5, availableToUser: 5, want: 95},
		{name: "just above 94 is rounded up", total: 1000, free: 59, availableToUser: 59, want: 95},
		{name: "94", total: 100, free: 6, availableToUser: 6, want: 94},
		{name: "space only root may use is left out", total: 100, free: 10, availableToUser: 5, want: 95},
		{name: "full for a normal user while root still has space", total: 100, free: 5, availableToUser: 0, want: 100},
		{name: "full", total: 100, free: 0, availableToUser: 0, want: 100},
		{name: "more free than the disk holds", total: 100, free: 120, availableToUser: 100, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := usedPercentOf(tc.total, tc.free, tc.availableToUser)
			if err != nil || got != tc.want {
				t.Errorf("usedPercentOf = %d, %v; want %d", got, err, tc.want)
			}
		})
	}
}

func TestUsedPercentOfADiskWithNoSizeIsAnError(t *testing.T) {
	if got, err := usedPercentOf(0, 0, 0); err == nil {
		t.Errorf("usedPercentOf(0, 0, 0) = %d, want an error", got)
	}
}

func TestDiskUsedPercentReadsTheDiskOfARealFolder(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skipf("nairid cannot ask %s how full a disk is", runtime.GOOS)
	}
	folder := t.TempDir()

	got, err := DiskUsedPercent(folder)
	if err != nil {
		t.Fatalf("DiskUsedPercent: %v", err)
	}
	if got < 0 || got > 100 {
		t.Fatalf("DiskUsedPercent = %d, want 0 to 100", got)
	}
	if runtime.GOOS == "windows" {
		return
	}

	output, err := exec.Command("df", "-kP", folder).Output()
	if err != nil {
		t.Fatalf("df: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 5 {
		t.Fatalf("cannot read df's output %q", output)
	}
	numbers := make([]int, 3)
	for i, field := range []string{fields[1], fields[3], strings.TrimSuffix(fields[4], "%")} {
		if numbers[i], err = strconv.Atoi(field); err != nil {
			t.Fatalf("cannot read df's output %q: %v", output, err)
		}
	}
	total, available, want := numbers[0], numbers[1], numbers[2]
	if runtime.GOOS == "darwin" {
		want = ((total-available)*100 + total - 1) / total
	}
	// Other programs write to the disk between the two reads.
	if got < want-1 || got > want+1 {
		t.Errorf("DiskUsedPercent = %d, want %d from df's output %q", got, want, output)
	}
}

func TestDiskUsedPercentOfAMissingFolderIsAnError(t *testing.T) {
	if got, err := DiskUsedPercent(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Errorf("DiskUsedPercent of a missing folder = %d, want an error", got)
	}
}
