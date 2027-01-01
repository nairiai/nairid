package utils

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"nairid/core/env"
)

func receivedFilesIn(t *testing.T, dir string) {
	t.Helper()
	before := env.AttachmentsDir
	env.AttachmentsDir = env.RenamedDir{Old: filepath.Join(t.TempDir(), "old"), New: dir}
	t.Cleanup(func() { env.AttachmentsDir = before })
}

// The folder is shared with every other nairid of the machine, so only what surely is ours and done may go, however
// old the rest is.
func TestRemoveFetchedFilesRemovesNothingElse(t *testing.T) {
	received := t.TempDir()
	receivedFilesIn(t, received)
	year := 365 * 24 * time.Hour
	for job, age := range map[string]time.Duration{"active": year, "ended": year, "ended_now": time.Minute, "unknown": year} {
		makeAgedFolder(t, filepath.Join(received, FetchedFilesSession(job)), age, "att_2.csv")
		makeAgedFolder(t, filepath.Join(received, "job_"+job), age, "att_1.png")
	}
	makeAgedFolder(t, filepath.Join(received, "ended", "fetched"), year, "a.txt")
	elsewhere := t.TempDir()
	makeAgedFolder(t, elsewhere, year, "private.txt")
	makeAgedFolder(t, filepath.Join(received, "job_ended_link"), year)
	if err := os.Symlink(elsewhere, filepath.Join(received, "job_ended_link", "fetched")); err != nil {
		t.Fatal(err)
	}

	hasEnded := func(jobID string) bool { return jobID != "active" && jobID != "unknown" }
	removed, err := RemoveFetchedFiles(hasEnded, time.Now().Add(-2*time.Hour))
	if err != nil || removed != 1 {
		t.Errorf("removed %d folders, %v, want 1", removed, err)
	}
	for path, want := range map[string]bool{
		"job_ended/fetched": false, "job_ended/att_1.png": true,
		"job_active/att_1.png": true, "job_active/fetched/att_2.csv": true,
		"job_ended_now/att_1.png": true, "job_ended_now/fetched/att_2.csv": true,
		"job_unknown/att_1.png": true, "job_unknown/fetched/att_2.csv": true,
		"ended/fetched/a.txt": true, "job_ended_link/fetched/private.txt": true,
	} {
		if _, err := os.Stat(filepath.Join(received, path)); (err == nil) != want {
			t.Errorf("%s exists = %v, want %v", path, err == nil, want)
		}
	}
}

func TestRemoveFetchedFilesKeepsThoseOfAJobThatComesBackDuringThePass(t *testing.T) {
	received := t.TempDir()
	receivedFilesIn(t, received)
	fetched := filepath.Join(received, FetchedFilesSession("j1"))
	makeAgedFolder(t, fetched, 3*time.Hour, "a.csv")
	asked := 0
	endedOnlyAtFirst := func(string) bool { asked++; return asked == 1 }
	if removed, err := RemoveFetchedFiles(endedOnlyAtFirst, time.Now().Add(-2*time.Hour)); removed != 0 || err != nil {
		t.Errorf("removed %d, %v, want 0", removed, err)
	}
	if _, err := os.Stat(filepath.Join(fetched, "a.csv")); err != nil {
		t.Error(err)
	}
}
