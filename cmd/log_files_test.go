package main

import (
	"os"
	"path/filepath"
	"testing"
)

// With NAIRI_LOG_FILES=false a start removes the daemon and session logs left from before, recent ones
// included, and opens no new log file; other files stay.
func TestLogFilesOffRemovesOldLogsAndWritesNone(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	t.Setenv("NAIRI_LOG_FILES", "false")
	daemonLogs := filepath.Join(configDir, "instances", "agent", "logs")
	sessionLogs := filepath.Join(configDir, "logs")
	for _, path := range []string{
		filepath.Join(daemonLogs, "eksecd-20261208-090000.log"),
		filepath.Join(sessionLogs, "claude-session-20261208-090000.log"),
		filepath.Join(sessionLogs, "codex-session-20261201-090000.log"),
		filepath.Join(sessionLogs, "cursor-session-20261101-090000.log"),
		filepath.Join(sessionLogs, "notes.txt"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if dir := sessionLogDir(configDir); dir != "" {
		t.Errorf("session logs go to %q, want none", dir)
	}
	runner := &CmdRunner{instanceNamespace: "agent"}
	logPath, err := runner.setupProgramLogging()
	if err != nil {
		t.Fatal(err)
	}
	if logPath != "" || runner.rotatingWriter != nil {
		t.Errorf("a log file was opened: %q", logPath)
	}

	daemonLeft, _ := os.ReadDir(daemonLogs)
	if len(daemonLeft) != 0 {
		t.Errorf("daemon logs left: %d", len(daemonLeft))
	}
	sessionLeft, _ := os.ReadDir(sessionLogs)
	if len(sessionLeft) != 1 || sessionLeft[0].Name() != "notes.txt" {
		t.Errorf("session folder holds %v, want only notes.txt", sessionLeft)
	}
}
