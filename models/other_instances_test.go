package models

import (
	"os"
	"path/filepath"
	"testing"
)

func instanceWithJobs(t *testing.T, instancesDir, agentID string, jobIDs ...string) *AppState {
	t.Helper()
	instanceDir := filepath.Join(instancesDir, agentID)
	if err := os.MkdirAll(instanceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	appState := NewAppState(agentID, filepath.Join(instanceDir, "state.json"))
	for _, jobID := range jobIDs {
		if err := appState.UpdateJobData(jobID, JobData{JobID: jobID}); err != nil {
			t.Fatal(err)
		}
	}
	return appState
}

// The jobs of every other instance of the config folder count, this instance's own jobs don't, and an
// instance that only has logs holds none.
func TestJobsHeldByOtherInstancesReadsEveryOtherInstance(t *testing.T) {
	instancesDir := filepath.Join(t.TempDir(), "instances")
	own := instanceWithJobs(t, instancesDir, "agent-a", "j_01M9J7AGC77J30QD2VH2YS4SSE")
	instanceWithJobs(t, instancesDir, "agent-b", "j_01M9J80JWM6E92NNB3G2FE0XWZ", "job_01M9J7A842JJ4N0AQ6D6DRRPMF")
	instanceWithJobs(t, instancesDir, "agent-c", "j_01M9J829AMWGDP7M4JTXFD8JV1")
	if err := os.MkdirAll(filepath.Join(instancesDir, "agent-that-never-saved", "logs"), 0o755); err != nil {
		t.Fatal(err)
	}

	held, err := own.JobsHeldByOtherInstances()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"j_01M9J80JWM6E92NNB3G2FE0XWZ", "job_01M9J7A842JJ4N0AQ6D6DRRPMF", "j_01M9J829AMWGDP7M4JTXFD8JV1"}
	if len(held) != len(want) {
		t.Errorf("held %d jobs, want %d: %v", len(held), len(want), held)
	}
	for _, jobID := range want {
		if !held[jobID] {
			t.Errorf("%s is missing", jobID)
		}
	}
}

// Another instance whose state file is broken or was set aside holds jobs nobody can name.
func TestJobsHeldByOtherInstancesRefusesAnInstanceItCannotRead(t *testing.T) {
	for name, breakState := range map[string]func(t *testing.T, statePath string){
		"broken state file": func(t *testing.T, statePath string) {
			if err := os.WriteFile(statePath, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"state file set aside": func(t *testing.T, statePath string) {
			if _, err := SetAsideUnreadableState(statePath); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			instancesDir := filepath.Join(t.TempDir(), "instances")
			own := instanceWithJobs(t, instancesDir, "agent-a")
			instanceWithJobs(t, instancesDir, "agent-b", "j_01M9J80JWM6E92NNB3G2FE0XWZ")
			breakState(t, filepath.Join(instancesDir, "agent-b", "state.json"))

			if held, err := own.JobsHeldByOtherInstances(); err == nil {
				t.Errorf("got %v and no error", held)
			}
		})
	}
}
