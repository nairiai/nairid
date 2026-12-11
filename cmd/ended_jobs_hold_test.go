package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"nairid/models"
	"nairid/services"
)

type sessionLogCleaner struct {
	services.CLIAgent
	cleanups int
}

func (s *sessionLogCleaner) CleanupOldLogs(int) error {
	s.cleanups++
	return nil
}

// After an unreadable state file nairid holds no jobs, so every job looks ended. The clean-up of ended
// jobs waits like the other clean-ups until the set-aside file is removed; expired session logs still go.
func TestEndedJobCleanupWaitsWhileTheStateFileIsSetAside(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	attachments := filepath.Join(configDir, "attachments", "j_01HZZZZZZZZZZZZZZZZZZZZZZZ")
	if err := os.MkdirAll(attachments, 0o755); err != nil {
		t.Fatal(err)
	}
	longAgo := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(attachments, longAgo, longAgo); err != nil {
		t.Fatal(err)
	}

	instanceDir := filepath.Join(configDir, "instances", "agent")
	if err := os.MkdirAll(instanceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(instanceDir, "state.json")
	if err := os.WriteFile(statePath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	asidePath, err := models.SetAsideUnreadableState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	appState := models.NewAppState("agent", statePath)
	appState.SetRepositoryContext(&models.RepositoryContext{})
	cleaner := &sessionLogCleaner{}
	runner := &CmdRunner{appState: appState, cliAgent: cleaner}
	reportUnsupported := true

	runner.cleanupEndedJobs(&reportUnsupported)

	if _, err := os.Stat(attachments); err != nil {
		t.Errorf("the attachments of a job the lost state forgot were removed: %v", err)
	}
	if cleaner.cleanups != 1 {
		t.Errorf("session logs were cleaned %d times, want 1", cleaner.cleanups)
	}

	if err := os.Remove(asidePath); err != nil {
		t.Fatal(err)
	}
	runner.cleanupEndedJobs(&reportUnsupported)

	if _, err := os.Stat(attachments); !os.IsNotExist(err) {
		t.Errorf("the attachments of an ended job stayed after the hold was cleared: %v", err)
	}
}
