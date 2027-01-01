package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"nairid/core/env"
	"nairid/models"
	"nairid/utils"
)

func agedAttachments(t *testing.T, configDir, jobID string) string {
	t.Helper()
	dir := filepath.Join(configDir, "attachments", jobID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	longAgo := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(dir, longAgo, longAgo); err != nil {
		t.Fatal(err)
	}
	return dir
}

func instanceOf(t *testing.T, configDir, agentID string) *models.AppState {
	t.Helper()
	instanceDir := filepath.Join(configDir, "instances", agentID)
	if err := os.MkdirAll(instanceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	appState := models.NewAppState(agentID, filepath.Join(instanceDir, "state.json"))
	appState.SetRepositoryContext(&models.RepositoryContext{})
	return appState
}

// Every nairid instance of one config folder saves to the same attachments folder. A job another instance
// holds keeps its folder, and while another instance's jobs can't be read no folder goes.
func TestEndedJobCleanupKeepsTheAttachmentsOfAJobAnotherInstanceHolds(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	const heldByTheOther = "j_01M9J80JWM6E92NNB3G2FE0XWZ"
	otherInstance := instanceOf(t, configDir, "agent-b")
	if err := otherInstance.UpdateJobData(heldByTheOther, models.JobData{JobID: heldByTheOther}); err != nil {
		t.Fatal(err)
	}
	runner := &CmdRunner{appState: instanceOf(t, configDir, "agent-a"), cliAgent: &sessionLogCleaner{}}
	reportUnsupported := true

	heldFolder := agedAttachments(t, configDir, heldByTheOther)
	endedFolder := agedAttachments(t, configDir, "job_01M8V8TG4VBT8G10NET68G2ANJ")
	runner.cleanupEndedJobs(&reportUnsupported)

	if _, err := os.Stat(heldFolder); err != nil {
		t.Errorf("the attachments of a job the other instance holds were removed: %v", err)
	}
	if _, err := os.Stat(endedFolder); !os.IsNotExist(err) {
		t.Errorf("the attachments of a job no instance holds stayed: %v", err)
	}

	otherStatePath := filepath.Join(configDir, "instances", "agent-b", "state.json")
	readableState, err := os.ReadFile(otherStatePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherStatePath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	endedFolder = agedAttachments(t, configDir, "j_01M8V8CJ2SATW1CHJRGQGFMXJH")
	runner.cleanupEndedJobs(&reportUnsupported)

	if _, err := os.Stat(endedFolder); err != nil {
		t.Errorf("a folder was removed while the other instance's jobs could not be read: %v", err)
	}

	if err := os.WriteFile(otherStatePath, readableState, 0o600); err != nil {
		t.Fatal(err)
	}
	runner.cleanupEndedJobs(&reportUnsupported)

	if _, err := os.Stat(endedFolder); !os.IsNotExist(err) {
		t.Errorf("the attachments of a job no instance holds stayed: %v", err)
	}
	if _, err := os.Stat(heldFolder); err != nil {
		t.Errorf("the attachments of a job the other instance holds were removed: %v", err)
	}
}

// What an agent fetched goes when its job ends. The files of the job's messages stay, as the job can go on.
func TestEndedJobCleanupRemovesWhatTheAgentFetched(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	appState := instanceOf(t, configDir, "agent-a")
	runner := &CmdRunner{appState: appState, cliAgent: &sessionLogCleaner{}}
	received := env.AttachmentsDir.Path()
	t.Cleanup(func() { _ = os.RemoveAll(received) })
	longAgo := time.Now().Add(-3 * time.Hour)
	for _, jobID := range []string{"j_open", "j_ended", "j_of_another_config"} {
		if err := os.MkdirAll(filepath.Join(received, utils.FetchedFilesSession(jobID)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(received, utils.FetchedFilesSession(jobID)), longAgo, longAgo); err != nil {
			t.Fatal(err)
		}
	}
	for _, jobID := range []string{"j_open", "j_ended"} {
		if err := appState.UpdateJobData(jobID, models.JobData{
			JobID: jobID, ClaudeSessionID: "session-" + jobID, UpdatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := appState.EndJob("j_ended"); err != nil {
		t.Fatal(err)
	}

	reportUnsupported := true
	runner.cleanupEndedJobs(&reportUnsupported)

	for jobID, want := range map[string]bool{"j_open": true, "j_ended": false, "j_of_another_config": true} {
		if _, err := os.Stat(filepath.Join(received, "job_"+jobID)); err != nil {
			t.Errorf("the folder of %s was removed: %v", jobID, err)
		}
		if _, err := os.Stat(filepath.Join(received, utils.FetchedFilesSession(jobID))); (err == nil) != want {
			t.Errorf("what %s fetched exists = %v, want %v", jobID, err == nil, want)
		}
	}
}
