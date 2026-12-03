package models

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// After a rollback, 0.0.142 reads the file and writes back only the keys it knows. Loaded again, the job
// reads as one whose session did not begin with the rules, so they go in front of the message.
func TestTheSessionHasRulesKeyIsSavedAndTheOlderVersionDropsIt(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	if err := NewAppState("agent", statePath).UpdateJobData("j1", JobData{
		JobID: "j1", ClaudeSessionID: "ses_1", Status: JobStatusCompleted, Mode: AgentModeAsk, SessionHasRules: true,
	}); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if !loaded.Jobs["j1"].SessionHasRules {
		t.Fatal("SessionHasRules = false after a load, want true")
	}

	written, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var old oldPersistedState
	if err := json.Unmarshal(written, &old); err != nil {
		t.Fatalf("0.0.142 could not read the file: %v", err)
	}
	oldJob := old.Jobs["j1"]
	if oldJob == nil || oldJob.ClaudeSessionID != "ses_1" || oldJob.Mode != AgentModeAsk {
		t.Fatalf("0.0.142 read the job as %+v", oldJob)
	}

	writeOldState(t, statePath, *oldJob)
	loaded, err = LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState after the older version wrote the file: %v", err)
	}
	if job := loaded.Jobs["j1"]; job.SessionHasRules || job.ClaudeSessionID != "ses_1" {
		t.Errorf("after the older version wrote the file the job has session %q and SessionHasRules %v, want ses_1 and false",
			job.ClaudeSessionID, job.SessionHasRules)
	}
}

func TestAJobWhoseSessionHasNoRulesSavesNoKey(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	if err := NewAppState("agent", statePath).UpdateJobData("j1", JobData{
		JobID: "j1", ClaudeSessionID: "ses_1", Status: JobStatusCompleted, Mode: AgentModeExecute,
	}); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(written), "session_has_rules") {
		t.Errorf("the file has session_has_rules:\n%s", written)
	}
}
