//go:build linux || darwin

package env

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func notInUse() error { return nil }

func testDir(t *testing.T) RenamedDir {
	t.Helper()
	config := filepath.Join(t.TempDir(), ".config")
	return RenamedDir{Old: filepath.Join(config, "eksecd"), New: filepath.Join(config, "nairid")}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func assertHolds(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Errorf("%s holds %q (%v), want %q", path, got, err, want)
	}
}

func assertMoved(t *testing.T, d RenamedDir) {
	t.Helper()
	if d.Path() != d.New {
		t.Errorf("Path = %s, want %s", d.Path(), d.New)
	}
	if info, err := os.Lstat(d.New); err != nil || !info.IsDir() {
		t.Errorf("%s is not a real folder: %v", d.New, err)
	}
	if !d.isOwnLink(d.Old) || !isDir(d.Old) {
		t.Errorf("%s is not a link to %s", d.Old, d.New)
	}
}

func setAside(t *testing.T, d RenamedDir) []string {
	t.Helper()
	found, err := filepath.Glob(d.New + ".set-aside-*")
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestMove(t *testing.T) {
	state := func(dir string) string { return filepath.Join(dir, "instances", "a", "state.json") }
	tests := []struct {
		name     string
		setUp    func(t *testing.T, d RenamedDir)
		want     string // what the state file holds afterwards, "" for none
		setAside int
	}{
		{"fresh install", func(*testing.T, RenamedDir) {}, "", 0},
		{"existing folder", func(t *testing.T, d RenamedDir) { write(t, state(d.Old), "jobs") }, "jobs", 0},
		{"a leftover of 0.0.90 beside it", func(t *testing.T, d RenamedDir) {
			write(t, state(d.Old), "jobs")
			write(t, state(d.New), "leftover")
		}, "jobs", 1},
		{"stopped before the swap", func(t *testing.T, d RenamedDir) {
			write(t, state(d.Old), "jobs")
			symlink(t, "nairid", d.New)
		}, "jobs", 0},
		{"the new name only, without a link", func(t *testing.T, d RenamedDir) { write(t, state(d.New), "jobs") }, "jobs", 0},
		{"moved before", func(t *testing.T, d RenamedDir) {
			write(t, state(d.New), "jobs")
			symlink(t, "nairid", d.Old)
		}, "jobs", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := testDir(t)
			tt.setUp(t, d)
			for range 2 { // the second start finds everything done
				if err := d.Move(notInUse); err != nil {
					t.Fatal(err)
				}
				assertMoved(t, d)
				if tt.want != "" {
					assertHolds(t, state(d.New), tt.want)
					assertHolds(t, state(d.Old), tt.want)
				}
				aside := setAside(t, d)
				if len(aside) != tt.setAside {
					t.Fatalf("set aside: %v, want %d", aside, tt.setAside)
				}
				for _, dir := range aside {
					assertHolds(t, state(dir), "leftover")
					if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0700 {
						t.Errorf("other users can read %s: %v, %v", dir, info.Mode(), err)
					}
				}
			}
		})
	}
}

func TestMove_WhileAnotherNairidRuns(t *testing.T) {
	d := testDir(t)
	write(t, filepath.Join(d.Old, ".env"), "jobs")
	write(t, filepath.Join(d.New, ".env"), "leftover")
	running := errors.New("another nairid is running")

	if err := d.Move(func() error { return running }); !errors.Is(err, running) {
		t.Errorf("Move = %v, want %v", err, running)
	}
	if d.Path() != d.Old {
		t.Errorf("Path = %s, want %s", d.Path(), d.Old)
	}
	assertHolds(t, filepath.Join(d.Old, ".env"), "jobs")
	assertHolds(t, filepath.Join(d.New, ".env"), "leftover")
}

func TestMove_LeavesTheUsersOwnLink(t *testing.T) {
	d := testDir(t)
	volume := filepath.Join(t.TempDir(), "volume")
	write(t, filepath.Join(volume, ".env"), "jobs")
	symlink(t, volume, d.Old)

	if err := d.Move(notInUse); err != nil {
		t.Fatal(err)
	}
	if d.Path() != d.Old {
		t.Errorf("Path = %s, want %s", d.Path(), d.Old)
	}
	if target, err := os.Readlink(d.Old); err != nil || target != volume {
		t.Errorf("the link leads to %s (%v), want %s", target, err, volume)
	}
	if _, err := os.Lstat(d.New); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s was made: %v", d.New, err)
	}
}

func TestMove_FailsAndKeepsTheOldFolder(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may write anywhere")
	}
	d := testDir(t)
	write(t, filepath.Join(d.Old, ".env"), "jobs")
	parent := filepath.Dir(d.Old)
	if err := os.Chmod(parent, 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0755) })

	if err := d.Move(notInUse); err == nil {
		t.Error("Move = nil in a folder nothing can be renamed in")
	}
	if d.Path() != d.Old {
		t.Errorf("Path = %s, want %s", d.Path(), d.Old)
	}
	assertHolds(t, filepath.Join(d.Old, ".env"), "jobs")
}

func TestMove_FailedSwapPutsTheLeftoverBack(t *testing.T) {
	d := testDir(t)
	write(t, filepath.Join(d.Old, ".env"), "jobs")
	write(t, filepath.Join(d.New, ".env"), "leftover")
	noSwap := errors.New("not on this disk")
	original := swapNames
	swapNames = func(string, string) error { return noSwap }
	t.Cleanup(func() { swapNames = original })

	if err := d.Move(notInUse); !errors.Is(err, noSwap) {
		t.Errorf("Move = %v, want %v", err, noSwap)
	}
	if d.Path() != d.Old {
		t.Errorf("Path = %s, want %s", d.Path(), d.Old)
	}
	assertHolds(t, filepath.Join(d.Old, ".env"), "jobs")
	assertHolds(t, filepath.Join(d.New, ".env"), "leftover")
	if aside := setAside(t, d); len(aside) != 0 {
		t.Errorf("still set aside: %v", aside)
	}
}

// The attachments folder is a level deeper than the one that is renamed around it.
func TestMove_BetweenTwoParents(t *testing.T) {
	tmp := t.TempDir()
	d := RenamedDir{
		Old: filepath.Join(tmp, "eksecd", "attachments"),
		New: filepath.Join(tmp, "nairid", "attachments"),
	}
	write(t, filepath.Join(tmp, "eksecd", "a.lock"), "")
	write(t, filepath.Join(d.Old, "s1", "file.pdf"), "pdf")

	if err := d.Move(notInUse); err != nil {
		t.Fatal(err)
	}
	assertMoved(t, d)
	assertHolds(t, filepath.Join(d.Old, "s1", "file.pdf"), "pdf")
	assertHolds(t, filepath.Join(d.New, "s1", "file.pdf"), "pdf")
	if _, err := os.Stat(filepath.Join(tmp, "eksecd", "a.lock")); err != nil {
		t.Errorf("the lock file is gone: %v", err)
	}
}

func TestMoveDefaultConfigDir_NotWithAChosenConfigDir(t *testing.T) {
	for _, variable := range []string{"NAIRI_CONFIG_DIR", "EKSEC_CONFIG_DIR"} {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv(variable, filepath.Join(home, "own"))
		old := filepath.Join(home, ".config", "eksecd")
		write(t, filepath.Join(old, ".env"), "jobs")

		if err := MoveDefaultConfigDir(notInUse); err != nil {
			t.Fatal(err)
		}
		if info, err := os.Lstat(old); err != nil || !info.IsDir() {
			t.Errorf("%s: %s was moved: %v", variable, old, err)
		}
		t.Setenv(variable, "")
	}
}
