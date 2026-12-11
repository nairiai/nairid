package utils

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func makeAgedFolder(t *testing.T, dir string, age time.Duration, files ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	modTime := time.Now().Add(-age)
	for _, name := range files {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, modTime, modTime); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(dir, modTime, modTime); err != nil {
		t.Fatal(err)
	}
}

// An ended job's attachment folder goes, files of a failed upload included; a held job's folder and one
// that changed within the grace period stay.
func TestRemoveEndedJobAttachmentsKeepsActiveAndRecentJobs(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	attachments := filepath.Join(configDir, "attachments")
	day := 24 * time.Hour
	makeAgedFolder(t, filepath.Join(attachments, "j_ended_empty"), 3*day)
	makeAgedFolder(t, filepath.Join(attachments, "j_ended_failed_upload"), 3*day, "report.pdf")
	makeAgedFolder(t, filepath.Join(attachments, "j_active"), 3*day, "chart.png")
	makeAgedFolder(t, filepath.Join(attachments, "j_starting"), time.Minute)

	held := func(jobID string) bool { return jobID == "j_active" }
	removed, err := RemoveEndedJobAttachments(held, time.Now().Add(-2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Errorf("removed %d folders, want 2", removed)
	}
	for name, want := range map[string]bool{
		"j_ended_empty": false, "j_ended_failed_upload": false, "j_active": true, "j_starting": true,
	} {
		_, err := os.Stat(filepath.Join(attachments, name))
		if got := err == nil; got != want {
			t.Errorf("%s exists = %v, want %v", name, got, want)
		}
	}
}

// A pass over many folders takes time. A job that comes back in that time keeps its folder.
func TestRemoveEndedJobAttachmentsKeepsAJobThatComesBackDuringThePass(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	cameBack := filepath.Join(configDir, "attachments", "j_came_back")
	makeAgedFolder(t, cameBack, 3*24*time.Hour)
	asked := 0
	heldFromTheSecondLookOn := func(string) bool {
		asked++
		return asked > 1
	}

	removed, err := RemoveEndedJobAttachments(heldFromTheSecondLookOn, time.Now().Add(-2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if removed != 0 {
		t.Errorf("removed %d folders, want 0", removed)
	}
	if _, err := os.Stat(cameBack); err != nil {
		t.Errorf("the folder of a job that came back was removed: %v", err)
	}
}
