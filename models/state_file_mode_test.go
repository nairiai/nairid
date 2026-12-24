package models

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestOnlyTheOwnerReadsStateFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix file modes")
	}
	// A glob character in the folder's own name must not hide the files.
	configDir := filepath.Join(t.TempDir(), "config[1]")
	own := filepath.Join(configDir, "instances", "own", "state.json")
	older := []string{
		own, own + ".tmp", own + unreadableStateMarker + "20261201T000000.000000000Z",
		filepath.Join(configDir, "instances", "stopped", "state.json"), filepath.Join(configDir, "state.json"),
	}
	for _, path := range older {
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0755), os.WriteFile(path, []byte("{}"), 0644)); err != nil {
			t.Fatal(err)
		}
	}

	RestrictStateFiles(configDir)
	for _, path := range older {
		requireMode(t, path)
	}

	if err := errors.Join(os.Remove(own), NewAppState("agent", own).UpdateJobData("job", JobData{JobID: "job"})); err != nil {
		t.Fatal(err)
	}
	requireMode(t, own)
}

func requireMode(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0600 {
		t.Errorf("%s has mode %o, want 600", path, mode)
	}
}
