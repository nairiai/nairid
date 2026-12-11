package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"nairid/models"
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
