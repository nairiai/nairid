//go:build !windows

package utils

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

// closedAgentFolder makes a folder in the agent user's home that nairid's own user may not open, with two
// folders, a file and a link to a folder in it. The stand-in for sudo opens the folder, as only its owner
// can, and runs the command nairid gave.
func closedAgentFolder(t *testing.T) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root opens every folder")
	}
	homes := t.TempDir()
	folder := filepath.Join(homes, "agentrunner", ".claude", "projects")
	for _, name := range []string{"first-project", "second-project"} {
		if err := os.MkdirAll(filepath.Join(folder, name, "subagents"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(folder, "a-file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(folder, "first-project"), filepath.Join(folder, "a-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(folder, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(folder, 0o755) })
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	stubAgentUser(t, homes, func(_ string, args ...string) *exec.Cmd {
		openThenRun := append([]string{"-c", `chmod 755 "$0" && exec "$@"`, folder}, args...)
		return exec.Command("sh", openThenRun...)
	})
	return folder
}

// One agent's Claude projects folder was closed to everyone but the agent user, and nairid could not list it.
func TestFolderNamesAsAgentUserListsAFolderOnlyTheAgentUserCanOpen(t *testing.T) {
	folder := closedAgentFolder(t)

	names, err := FolderNamesAsAgentUser(folder)

	slices.Sort(names)
	if err != nil || !slices.Equal(names, []string{"first-project", "second-project"}) {
		t.Errorf("names = %q, %v; want the two folders and neither the file nor the link", names, err)
	}
}

// The agent user names its folders. A name with a line break in it stays one name, so no part of it can
// pass for a folder that is not there.
func TestFolderNamesAsAgentUserKeepsANameWithALineBreakWhole(t *testing.T) {
	folder := closedAgentFolder(t)
	const twoLines = "first-line\nsecond-line"
	if err := os.Chmod(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(folder, twoLines), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(folder, 0o000); err != nil {
		t.Fatal(err)
	}

	names, err := FolderNamesAsAgentUser(folder)

	slices.Sort(names)
	if err != nil || !slices.Equal(names, []string{twoLines, "first-project", "second-project"}) {
		t.Errorf("names = %q, %v; want the three folders, the one with a line break as one name", names, err)
	}
}

// A folder nairid can open is not a reason to start a command as the agent user.
func TestFolderNamesAsAgentUserListsAFolderItCanOpenItself(t *testing.T) {
	folder := agentFolderReadBy(t, "exit 1")
	if err := os.MkdirAll(filepath.Join(folder, "first-project"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "a-file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	names, err := FolderNamesAsAgentUser(folder)

	if err != nil || !slices.Equal(names, []string{"first-project"}) {
		t.Errorf("names = %q, %v; want the one folder, listed without the agent user", names, err)
	}
}

func TestFolderNamesAsAgentUserSaysAMissingFolderIsMissing(t *testing.T) {
	folder := agentFolderReadBy(t, "exit 1")

	_, err := FolderNamesAsAgentUser(filepath.Join(folder, "never-made"))

	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error = %v, want one that says the folder does not exist", err)
	}
}

// A closed folder outside the agent user's home is not the agent user's to list.
func TestFolderNamesAsAgentUserDoesNotListAClosedFolderOutsideTheAgentHome(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens every folder")
	}
	agentFolderReadBy(t, "echo /outside/listed-as-the-agent-user")
	outside := filepath.Join(t.TempDir(), "projects")
	if err := os.Mkdir(outside, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(outside, 0o755) })

	names, err := FolderNamesAsAgentUser(outside)

	if !errors.Is(err, fs.ErrPermission) || len(names) != 0 {
		t.Errorf("names = %q, error = %v; want the folder refused", names, err)
	}
}

func closedAgentFolderListedBy(t *testing.T, script string) string {
	t.Helper()
	folder := closedAgentFolder(t)
	runAsUser = func(string, ...string) *exec.Cmd { return exec.Command("sh", "-c", script) }
	return folder
}

func TestFolderNamesAsAgentUserGivesUpOnAListingThatHangs(t *testing.T) {
	folder := closedAgentFolderListedBy(t, "sleep 30 & wait")
	shortenAgentUserCommandTimeout(t)

	started := time.Now()
	_, err := FolderNamesAsAgentUser(folder)

	if err == nil || !strings.Contains(err.Error(), "stopped after") {
		t.Errorf("error = %v, want the listing stopped after the timeout", err)
	}
	if waited := time.Since(started); waited > 10*time.Second {
		t.Errorf("waited %s for a listing that hangs", waited)
	}
}

// A folder with more folders than nairid lists is reported, not cleaned by the names that fit.
func TestFolderNamesAsAgentUserRefusesMoreNamesThanItKeeps(t *testing.T) {
	folder := closedAgentFolderListedBy(t, "yes /home/agentrunner/.claude/projects/one-more | head -c 2000000")

	names, err := FolderNamesAsAgentUser(folder)

	if err == nil || !strings.Contains(err.Error(), "more folders than nairid lists") {
		t.Errorf("%d names, error = %v; want the folder refused", len(names), err)
	}
}
