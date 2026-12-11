//go:build !windows

package utils

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// agentFolderReadBy makes a folder in the agent user's home and stands script in for the sudo command on it.
func agentFolderReadBy(t *testing.T, script string) string {
	t.Helper()
	homes := t.TempDir()
	stubAgentUser(t, homes, func(string, ...string) *exec.Cmd {
		return exec.Command("sh", "-c", script)
	})
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	folder := filepath.Join(homes, "agentrunner", "project")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	return folder
}

// The agent user can stop the find that reads its folder. nairid gives up after the timeout, also when
// the kill leaves a child that still holds the output.
func TestLatestChangeAsAgentUserGivesUpOnAReadThatHangs(t *testing.T) {
	folder := agentFolderReadBy(t, "sleep 30 & wait")
	shortenAgentUserCommandTimeout(t)

	started := time.Now()
	_, err := LatestChangeAsAgentUser(folder)

	if err == nil || !strings.Contains(err.Error(), "stopped after") {
		t.Errorf("error = %v, want the read stopped after the timeout", err)
	}
	if waited := time.Since(started); waited > 10*time.Second {
		t.Errorf("waited %s for a read that hangs", waited)
	}
}

// The agent user can make find print an error per folder it locks. nairid keeps the start of that text only.
func TestLatestChangeAsAgentUserKeepsOnlyTheStartOfALongError(t *testing.T) {
	folder := agentFolderReadBy(t, "head -c 1000000 /dev/zero | tr '\\0' 'e' >&2; exit 1")

	_, err := LatestChangeAsAgentUser(folder)

	if err == nil || len(err.Error()) > 2*keptStderrBytes {
		t.Errorf("error is %d bytes, want one of at most %d", len(err.Error()), 2*keptStderrBytes)
	}
}

// A folder with more files than nairid checks is reported and kept, not judged by the times that fit.
func TestLatestChangeAsAgentUserRefusesMoreChangeTimesThanItKeeps(t *testing.T) {
	folder := agentFolderReadBy(t, "yes 1700000000 | head -c 2000000")

	changed, err := LatestChangeAsAgentUser(folder)

	if err == nil || !strings.Contains(err.Error(), "more files than nairid checks") {
		t.Errorf("changed = %v, error = %v; want the folder refused", changed, err)
	}
}

func TestLatestChangeAsAgentUserReadsTheNewestTime(t *testing.T) {
	folder := agentFolderReadBy(t, "printf '1700000000\\n1800000000\\n1750000000\\n'")

	changed, err := LatestChangeAsAgentUser(folder)

	if err != nil || !changed.Equal(time.Unix(1800000000, 0)) {
		t.Errorf("changed = %v, %v; want the newest of the three times", changed, err)
	}
}

func shortenAgentUserCommandTimeout(t *testing.T) {
	t.Helper()
	oldTimeout := agentUserCommandTimeout
	agentUserCommandTimeout = 200 * time.Millisecond
	t.Cleanup(func() { agentUserCommandTimeout = oldTimeout })
}

// The agent user can stop the rm too, or lock folders so that rm prints an error for each file in them.
func TestRemoveAllAsAgentUserGivesUpOnARemoveThatHangs(t *testing.T) {
	folder := agentFolderReadBy(t, "sleep 30 & wait")
	shortenAgentUserCommandTimeout(t)

	started := time.Now()
	err := RemoveAllAsAgentUser(folder)

	if err == nil || !strings.Contains(err.Error(), "stopped after") {
		t.Errorf("error = %v, want the remove stopped after the timeout", err)
	}
	if waited := time.Since(started); waited > 10*time.Second {
		t.Errorf("waited %s for a remove that hangs", waited)
	}
}

func TestRemoveAllAsAgentUserKeepsOnlyTheStartOfALongError(t *testing.T) {
	folder := agentFolderReadBy(t, "head -c 1000000 /dev/zero | tr '\\0' 'e' >&2; exit 1")

	err := RemoveAllAsAgentUser(folder)

	if err == nil || len(err.Error()) > 2*keptStderrBytes {
		t.Errorf("error is %d bytes, want one of at most %d", len(err.Error()), 2*keptStderrBytes)
	}
}

func TestRemoveAllAsAgentUserRemovesAFolderOutsideTheAgentHomeItself(t *testing.T) {
	agentFolderReadBy(t, "exit 1")
	outside := filepath.Join(t.TempDir(), "project")
	if err := os.MkdirAll(filepath.Join(outside, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := RemoveAllAsAgentUser(outside); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Errorf("the folder stayed: %v", err)
	}
}
