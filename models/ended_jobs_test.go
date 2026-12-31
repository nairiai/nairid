package models

import (
	"path/filepath"
	"testing"
	"time"
)

func TestEndedJobsSurviveARestartUntilForgotten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	state := NewAppState("agent", path)
	lastTurn := time.Now().Add(-48 * time.Hour)
	for jobID, session := range map[string]string{"with": "session-1", "without": ""} {
		if err := state.UpdateJobData(jobID, JobData{JobID: jobID, BranchName: "b", ClaudeSessionID: session, UpdatedAt: lastTurn}); err != nil {
			t.Fatal(err)
		}
		if err := state.EndJob(jobID); err != nil {
			t.Fatal(err)
		}
	}
	loaded, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	restarted := NewAppState("agent", path)
	restarted.RestoreEndedJobs(loaded.EndedJobs)
	if ids := restarted.EndedJobIDs(); len(ids) != 1 || ids[0] != "with" {
		t.Fatalf("ended jobs after a restart: %v", ids)
	}

	if n, err := restarted.ForgetEndedJobs(lastTurn.Add(-time.Hour)); n != 0 || err != nil {
		t.Fatalf("forgot %d too early, %v", n, err)
	}
	if reopened, err := restarted.ReopenJob("with"); !reopened || err != nil {
		t.Fatalf("reopened %v, %v", reopened, err)
	}
	job, open := restarted.GetJobData("with")
	if !open || job.ClaudeSessionID != "session-1" || time.Since(job.UpdatedAt) > time.Minute || len(restarted.EndedJobIDs()) != 0 {
		t.Fatalf("reopened as %+v", job)
	}

	if err := state.RemoveJob("with"); err != nil {
		t.Fatal(err)
	}
	if ids := state.EndedJobIDs(); len(ids) != 0 {
		t.Errorf("a job moved to another agent is still kept: %v", ids)
	}
}
