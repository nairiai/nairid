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
	configDir := t.TempDir()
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

	// One instance that can't be listed must not keep the others from being restricted.
	unlisted := filepath.Join(configDir, "instances", "a")
	if err := os.Mkdir(unlisted, 0300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unlisted, 0700) })

	RestrictStateFiles(configDir)
	for _, path := range older {
		requireMode(t, path)
	}

	// Another process may leave a temporary file after the start.
	if err := os.Chmod(own+".tmp", 0644); err != nil {
		t.Fatal(err)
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
