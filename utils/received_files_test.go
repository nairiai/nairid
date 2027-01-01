package utils

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"nairid/core/env"
)

func TestRemoveOldReceivedFiles(t *testing.T) {
	received := t.TempDir()
	before := env.AttachmentsDir
	env.AttachmentsDir = env.RenamedDir{Old: filepath.Join(t.TempDir(), "old"), New: received}
	t.Cleanup(func() { env.AttachmentsDir = before })
	elsewhere := t.TempDir()
	makeAgedFolder(t, elsewhere, 90*24*time.Hour, "private.txt")
	hours, long := 3*time.Hour, 31*24*time.Hour
	for job, age := range map[string]time.Duration{
		"active": long, "ended": hours, "ended_now": time.Minute, "of_another_config": hours, "forgotten": long,
	} {
		makeAgedFolder(t, filepath.Join(received, FetchedFilesSession(job)), age, "att_2.csv")
		makeAgedFolder(t, filepath.Join(received, "job_"+job), age, "att_1.png")
	}
	makeAgedFolder(t, filepath.Join(received, "something_else"), long, "a.txt")
	if err := os.Symlink(elsewhere, filepath.Join(received, "job_link")); err != nil {
		t.Fatal(err)
	}

	hasEnded := func(jobID string) bool { return jobID == "ended" || jobID == "ended_now" }
	isKept := func(jobID string) bool { return jobID == "active" || hasEnded(jobID) }
	removed, err := RemoveOldReceivedFiles(hasEnded, isKept, time.Now().Add(-2*time.Hour), time.Now().AddDate(0, 0, -30))
	if err != nil || removed != 2 {
		t.Errorf("removed %d folders, %v, want 2", removed, err)
	}
	for path, want := range map[string]bool{
		"job_active/att_1.png": true, "job_active/fetched/att_2.csv": true,
		"job_ended/att_1.png": true, "job_ended/fetched": false,
		"job_ended_now/fetched/att_2.csv":         true,
		"job_of_another_config/fetched/att_2.csv": true,
		"job_forgotten":                           false,
		"something_else/a.txt":                    true,
		"job_link/private.txt":                    true,
	} {
		if _, err := os.Stat(filepath.Join(received, path)); (err == nil) != want {
			t.Errorf("%s exists = %v, want %v", path, err == nil, want)
		}
	}
}
