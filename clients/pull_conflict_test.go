package clients

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A stopped pull that cannot be undone is not ErrPullConflict: the job must not move to a new branch and
// run its turn in a folder that is still in the middle of a rebase. Git's text stays out of the error.
func TestPullLatestInWorktree_AStoppedPullThatCannotBeUndoneIsNotAConflictToMoveOffFrom(t *testing.T) {
	clonePath, _, cleanup := setupTestGitRepoWithBareOrigin(t)
	defer cleanup()
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	write := func(dir, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	run(clonePath, "checkout", "-b", "job-branch")
	write(clonePath, "base\n")
	run(clonePath, "add", "f.txt")
	run(clonePath, "commit", "-m", "add f")
	run(clonePath, "push", "-u", "origin", "job-branch")
	originURL, err := exec.Command("git", "-C", clonePath, "remote", "get-url", "origin").Output()
	if err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	run("", "clone", "--branch", "job-branch", strings.TrimSpace(string(originURL)), other)
	run(other, "config", "user.email", "test@example.com")
	run(other, "config", "user.name", "Test User")
	write(other, "remote\n")
	run(other, "commit", "-am", "remote edit")
	run(other, "push")
	write(clonePath, "job\n")
	run(clonePath, "commit", "-am", "the job's commit")

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	wrapper := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1 $2\" = \"rebase --abort\" ]; then exit 1; fi\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(wrapper, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", wrapper+string(os.PathListSeparator)+os.Getenv("PATH"))

	err = NewGitClient().PullLatestInWorktree(clonePath)
	if !errors.Is(err, ErrPullNotUndone) || errors.Is(err, ErrPullConflict) {
		t.Fatalf("got %v, want ErrPullNotUndone and not ErrPullConflict", err)
	}
	for _, gitText := range []string{"CONFLICT", "hint:", "Output:"} {
		if strings.Contains(err.Error(), gitText) {
			t.Errorf("the error carries git's text: %q", err)
		}
	}
}
