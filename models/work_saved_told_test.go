package models

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// work_saved_told is one key more. An older version reads a file that has it and ignores it; a file an older
// version wrote, without it, reads as told for no branch; and a job with nothing told is saved without it.
func TestTheBranchTheWorkSavedLineWasToldForIsAKeyOlderVersionsIgnore(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	const branch = "nairid/fix-login"
	if err := NewAppState("agent", statePath).UpdateJobData("j1", JobData{JobID: "j1", BranchName: branch, WorkSavedTold: branch}); err != nil {
		t.Fatal(err)
	}
	if loaded, err := LoadState(statePath); err != nil || loaded.Jobs["j1"].WorkSavedTold != branch {
		t.Fatalf("read back as %+v, %v", loaded, err)
	}
	written, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var old oldPersistedState
	if err := json.Unmarshal(written, &old); err != nil || old.Jobs["j1"] == nil || old.Jobs["j1"].BranchName != branch {
		t.Fatalf("an older version read the file as %+v, %v", old.Jobs["j1"], err)
	}

	writeOldState(t, statePath, oldJobData{JobID: "j1", BranchName: branch, Status: JobStatusCompleted})
	if loaded, err := LoadState(statePath); err != nil || loaded.Jobs["j1"].WorkSavedTold != "" {
		t.Errorf("a file an older version wrote reads as %+v, %v", loaded.Jobs["j1"], err)
	}

	if err := NewAppState("agent", statePath).UpdateJobData("j1", JobData{JobID: "j1", BranchName: branch}); err != nil {
		t.Fatal(err)
	}
	if written, _ := os.ReadFile(statePath); bytes.Contains(written, []byte(`"work_saved_told"`)) {
		t.Errorf("the state file holds work_saved_told though nothing was told")
	}
}
