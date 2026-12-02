package models

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTheSessionFolderIsSavedAndLoadsInBothVersions(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	if err := NewAppState("agent", statePath).UpdateJobData("j1", JobData{
		JobID: "j1", BranchName: "nairid/fix-login", ClaudeSessionID: "ses_1", Status: JobStatusCompleted,
		Mode: AgentModeExecute, SessionFolder: "/srv/acme-api",
	}); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if got := loaded.Jobs["j1"].SessionFolder; got != "/srv/acme-api" {
		t.Errorf("SessionFolder = %q after a load, want /srv/acme-api", got)
	}

	written, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var old oldPersistedState
	if err := json.Unmarshal(written, &old); err != nil {
		t.Fatalf("0.0.142 could not read the file: %v", err)
	}
	if oldJob := old.Jobs["j1"]; oldJob == nil || oldJob.ClaudeSessionID != "ses_1" {
		t.Fatalf("0.0.142 read the job as %+v", oldJob)
	}
}

func TestAJobFromTheOlderVersionHasNoSessionFolder(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	writeOldState(t, statePath, oldJobData{
		JobID: "j1", BranchName: "nairid/fix-login", ClaudeSessionID: "ses_1", Status: JobStatusCompleted,
		Mode: AgentModeExecute, UpdatedAt: time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC),
	})

	loaded, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if got := loaded.Jobs["j1"].SessionFolder; got != "" {
		t.Errorf("SessionFolder = %q, want empty: the older version's tool did not start in the job's folder", got)
	}
}
