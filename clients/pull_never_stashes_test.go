package clients

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// No pull nairid runs stashes: not with --autostash, not with git stash. Edits a turn left are saved for their
// job before the pull, so a stash could only put them where the agent's own `git stash pop` finds them. Each
// way a job's folder is pulled runs here with an edit in it, a branch that follows its namesake on origin and
// one that follows none.
func TestNoPullStashesTheEditsInTheFolder(t *testing.T) {
	cases := []struct {
		name     string
		worktree bool
		upstream bool
	}{
		{"the shared clone, a branch that follows origin", false, true},
		{"the shared clone, a branch that follows none", false, false},
		{"a job's worktree, a branch that follows origin", true, true},
		{"a job's worktree, a branch that follows none", true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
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
			dir := clonePath
			if c.worktree {
				dir = filepath.Join(t.TempDir(), "job")
				run(clonePath, "worktree", "add", "-q", "-b", "nairid/job", dir, "main")
			} else {
				run(clonePath, "checkout", "-q", "-b", "nairid/job")
			}
			if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("base\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			run(dir, "add", "f.txt")
			run(dir, "commit", "-q", "-m", "add f")
			if c.upstream {
				run(dir, "push", "-q", "-u", "origin", "nairid/job")
			} else {
				run(dir, "push", "-q", "origin", "nairid/job")
			}
			if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("edit a turn left\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			realGit, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			wrapper := t.TempDir()
			calls := filepath.Join(wrapper, "calls")
			script := "#!/bin/sh\necho \"$*\" >> '" + calls + "'\nexec '" + realGit + "' \"$@\"\n"
			if err := os.WriteFile(filepath.Join(wrapper, "git"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", wrapper+string(os.PathListSeparator)+os.Getenv("PATH"))

			client := NewGitClient()
			client.SetRepoPathProvider(func() string { return clonePath })
			if c.worktree {
				err = client.PullLatestInWorktree(dir)
			} else {
				err = client.PullLatest()
			}
			t.Logf("pull: %v", err)

			recorded, _ := os.ReadFile(calls)
			pulled := false
			for _, call := range strings.Split(strings.TrimSpace(string(recorded)), "\n") {
				args := strings.Fields(call)
				if len(args) > 0 && args[0] == "pull" {
					pulled = true
				}
				for _, arg := range args {
					if strings.Contains(strings.ToLower(arg), "autostash") || arg == "stash" {
						t.Errorf("a pull path ran git %s", call)
					}
				}
			}
			if !pulled {
				t.Fatalf("no pull ran; git calls:\n%s", recorded)
			}
		})
	}
}
