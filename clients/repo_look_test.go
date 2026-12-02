//go:build !windows

package clients

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// lookWorktree is a job's worktree of a clone of a bare remote, on nairid/job_1 cut from origin/main, with
// one file pushed on the branch, so it starts with all its work on GitHub.
func lookWorktree(t *testing.T) (worktree string, git func(dir string, args ...string) string) {
	t.Helper()
	t.Setenv("AGENT_EXEC_USER", "")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, name := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(name, "test")
	}
	git = func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	remote, clone := resolvedTempDir(t), resolvedTempDir(t)
	worktree = filepath.Join(resolvedTempDir(t), "job_1", "acme", "api")
	git(remote, "init", "-q", "--bare", "-b", "main")
	git(clone, "init", "-q", "-b", "main")
	git(clone, "commit", "-q", "--allow-empty", "-m", "base")
	git(clone, "remote", "add", "origin", remote)
	git(clone, "push", "-q", "-u", "origin", "main")
	git(clone, "worktree", "add", "-q", "--no-track", worktree, "-b", "nairid/job_1", "origin/main")
	writeTestFile(t, filepath.Join(worktree, "tracked.txt"))
	git(worktree, "add", "tracked.txt")
	git(worktree, "commit", "-q", "-m", "work")
	git(worktree, "push", "-q", "origin", "nairid/job_1")
	return worktree, git
}

func TestWorkNotOnGitHub(t *testing.T) {
	for _, tc := range []struct {
		why    string
		change func(t *testing.T, worktree string, git func(dir string, args ...string) string)
		want   string
	}{
		{"all on GitHub", func(*testing.T, string, func(string, ...string) string) {}, ""},
		{"a file git does not know", func(t *testing.T, worktree string, _ func(string, ...string) string) {
			writeTestFile(t, filepath.Join(worktree, "deep", "new.txt"))
		}, WorkNotCommitted},
		{"a changed file", func(t *testing.T, worktree string, _ func(string, ...string) string) {
			if err := os.WriteFile(filepath.Join(worktree, "tracked.txt"), []byte("changed"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, WorkNotCommitted},
		{"a deleted file", func(t *testing.T, worktree string, _ func(string, ...string) string) {
			if err := os.Remove(filepath.Join(worktree, "tracked.txt")); err != nil {
				t.Fatal(err)
			}
		}, WorkNotCommitted},
		{"a commit not pushed", func(t *testing.T, worktree string, git func(string, ...string) string) {
			git(worktree, "commit", "-q", "--allow-empty", "-m", "not pushed")
		}, CommitsNotOnGitHub},
		{"a branch never pushed, with a commit", func(t *testing.T, worktree string, git func(string, ...string) string) {
			git(worktree, "checkout", "-q", "-b", "nairid/other")
			git(worktree, "commit", "-q", "--allow-empty", "-m", "not pushed")
		}, CommitsNotOnGitHub},
		{"a branch never pushed, with no commit of its own", func(t *testing.T, worktree string, git func(string, ...string) string) {
			git(worktree, "checkout", "-q", "-b", "nairid/other")
		}, ""},
		{"a commit not pushed on a branch HEAD left for a pushed one", func(t *testing.T, worktree string, git func(string, ...string) string) {
			git(worktree, "commit", "-q", "--allow-empty", "-m", "not pushed")
			git(worktree, "checkout", "-q", "-b", "fix/x", "origin/main")
			git(worktree, "push", "-q", "-u", "origin", "fix/x")
		}, CommitsNotOnGitHub},
		{"a commit HEAD was on, on no branch any more", func(t *testing.T, worktree string, git func(string, ...string) string) {
			git(worktree, "checkout", "-q", "-b", "nairid/other")
			git(worktree, "commit", "-q", "--allow-empty", "-m", "not pushed")
			git(worktree, "checkout", "-q", "nairid/job_1")
			git(worktree, "branch", "-q", "-D", "nairid/other")
		}, CommitsNotOnGitHub},
		{"a commit HEAD was never on, on a branch HEAD was on", func(t *testing.T, worktree string, git func(string, ...string) string) {
			git(worktree, "checkout", "-q", "-b", "nairid/other")
			git(worktree, "checkout", "-q", "nairid/job_1")
			commit := git(worktree, "commit-tree", "-p", "HEAD", "-m", "not pushed", "HEAD^{tree}")
			git(worktree, "update-ref", "refs/heads/nairid/other", commit)
		}, CommitsNotOnGitHub},
		{"merged on GitHub and its branch deleted there", func(t *testing.T, worktree string, git func(string, ...string) string) {
			git(worktree, "push", "-q", "origin", "HEAD:main")
			git(worktree, "push", "-q", "origin", "--delete", "nairid/job_1")
			git(worktree, "fetch", "-q", "--prune", "origin")
		}, ""},
		{"a change hidden by skip-worktree", func(t *testing.T, worktree string, git func(string, ...string) string) {
			git(worktree, "update-index", "--skip-worktree", "tracked.txt")
			if err := os.WriteFile(filepath.Join(worktree, "tracked.txt"), []byte("changed"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, WorkHidden},
		{"a change hidden by assume-unchanged", func(t *testing.T, worktree string, git func(string, ...string) string) {
			git(worktree, "update-index", "--assume-unchanged", "tracked.txt")
			if err := os.WriteFile(filepath.Join(worktree, "tracked.txt"), []byte("changed"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, WorkHidden},
		{"no reflog", func(t *testing.T, worktree string, git func(string, ...string) string) {
			if err := os.Remove(git(worktree, "rev-parse", "--path-format=absolute", "--git-path", "logs/HEAD")); err != nil {
				t.Fatal(err)
			}
		}, WorkNoReflog},
		{"a reflog that cannot be read", func(t *testing.T, worktree string, git func(string, ...string) string) {
			if os.Geteuid() == 0 {
				t.Skip("root reads any file")
			}
			reflog := git(worktree, "rev-parse", "--path-format=absolute", "--git-path", "logs/HEAD")
			if err := os.Chmod(reflog, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(reflog, 0o644) })
		}, WorkNoReflog},
		{"no branch", func(t *testing.T, worktree string, git func(string, ...string) string) {
			git(worktree, "checkout", "-q", "--detach")
		}, WorkNotOnABranch},
	} {
		t.Run(tc.why, func(t *testing.T) {
			worktree, git := lookWorktree(t)
			tc.change(t, worktree, git)

			got, err := WorkNotOnGitHub(worktree)

			if err != nil || got != tc.want {
				t.Errorf("WorkNotOnGitHub = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestWorkNotOnGitHub_FailsForAFolderGitDoesNotSeeAsItsOwn(t *testing.T) {
	worktree, git := lookWorktree(t)
	parent, parentRemote := filepath.Dir(filepath.Dir(filepath.Dir(worktree))), resolvedTempDir(t)
	git(parentRemote, "init", "-q", "--bare", "-b", "main")
	git(parent, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(parent, ".git", "info", "exclude"), []byte("*\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(parent, "commit", "-q", "--allow-empty", "-m", "a repo above the job folder, all on GitHub")
	git(parent, "remote", "add", "origin", parentRemote)
	git(parent, "push", "-q", "-u", "origin", "main")
	if err := os.Remove(filepath.Join(worktree, ".git")); err != nil {
		t.Fatal(err)
	}

	if got, err := WorkNotOnGitHub(worktree); err == nil {
		t.Errorf("WorkNotOnGitHub of a folder that is not a repo of its own = %q, want an error", got)
	}
}

func TestWorkNotOnGitHub_RunsNoCommandFromTheFoldersConfig(t *testing.T) {
	worktree, git := lookWorktree(t)
	marks := resolvedTempDir(t)
	hooks := filepath.Join(marks, "hooks")
	script := func(path, mark string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\ntouch "+filepath.Join(marks, mark)+"\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script(filepath.Join(hooks, "post-index-change"), "hook-ran")
	script(filepath.Join(marks, "fsmonitor"), "fsmonitor-ran")
	script(filepath.Join(marks, "pager"), "pager-ran")
	script(filepath.Join(marks, "gpg"), "gpg-ran")
	git(worktree, "config", "core.hooksPath", hooks)
	git(worktree, "config", "core.fsmonitor", filepath.Join(marks, "fsmonitor"))
	git(worktree, "config", "core.pager", filepath.Join(marks, "pager"))
	git(worktree, "config", "log.showSignature", "true")
	git(worktree, "config", "gpg.program", filepath.Join(marks, "gpg"))
	signed := filepath.Join(marks, "signed")
	if err := os.WriteFile(signed, []byte("tree "+git(worktree, "rev-parse", "HEAD^{tree}")+"\nparent "+git(worktree, "rev-parse", "HEAD")+
		"\nauthor test <test> 1700000000 +0000\ncommitter test <test> 1700000000 +0000\ngpgsig -----BEGIN PGP SIGNATURE-----\n \n"+
		" AAAA\n -----END PGP SIGNATURE-----\n\nsigned\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(worktree, "reset", "-q", "--hard", git(worktree, "hash-object", "-t", "commit", "-w", signed))
	git(worktree, "push", "-q", "origin", "nairid/job_1")
	time.Sleep(1100 * time.Millisecond)
	now := time.Now()
	if err := os.Chtimes(filepath.Join(worktree, "tracked.txt"), now, now); err != nil {
		t.Fatal(err)
	}

	if got, err := WorkNotOnGitHub(worktree); err != nil || got != "" {
		t.Fatalf("WorkNotOnGitHub = %q, %v; want all on GitHub", got, err)
	}
	for _, mark := range []string{"hook-ran", "fsmonitor-ran", "pager-ran", "gpg-ran"} {
		if exists(filepath.Join(marks, mark)) {
			t.Errorf("the look ran a command the folder's config names (%s)", mark)
		}
	}
}

func TestWorkNotOnGitHub_WritesNoIndex(t *testing.T) {
	worktree, git := lookWorktree(t)
	index := git(worktree, "rev-parse", "--path-format=absolute", "--git-path", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(worktree, "tracked.txt"), past, past); err != nil {
		t.Fatal(err)
	}

	if got, err := WorkNotOnGitHub(worktree); err != nil || got != "" {
		t.Fatalf("WorkNotOnGitHub = %q, %v; want all on GitHub", got, err)
	}
	if after, err := os.ReadFile(index); err != nil || string(after) != string(before) {
		t.Errorf("the look wrote the index of the folder it looked at (%v)", err)
	}
}

func TestWorkNotOnGitHub_FetchesNoMissingObject(t *testing.T) {
	worktree, git := lookWorktree(t)
	clone := git(worktree, "rev-parse", "--path-format=absolute", "--git-common-dir")
	tree := git(worktree, "rev-parse", "HEAD^{tree}")
	marks := resolvedTempDir(t)
	uploadPack := filepath.Join(marks, "upload-pack")
	if err := os.WriteFile(uploadPack, []byte("#!/bin/sh\ntouch "+filepath.Join(marks, "fetched")+"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(clone, "config", "core.repositoryformatversion", "1")
	git(clone, "config", "extensions.partialClone", "origin")
	git(clone, "config", "remote.origin.promisor", "true")
	git(clone, "config", "remote.origin.uploadpack", uploadPack)
	if err := os.Remove(filepath.Join(clone, "objects", tree[:2], tree[2:])); err != nil {
		t.Fatal(err)
	}

	if got, err := WorkNotOnGitHub(worktree); err == nil {
		t.Errorf("WorkNotOnGitHub with an object missing = %q, want an error", got)
	}
	if exists(filepath.Join(marks, "fetched")) {
		t.Error("the look fetched a missing object, which runs the upload-pack the folder's config names")
	}
}

func TestWorkNotOnGitHub_ReadsOnlyWhatGitAnswers(t *testing.T) {
	worktree, git := lookWorktree(t)
	if err := os.WriteFile(filepath.Join(worktree, ".gitattributes"), []byte("tracked.txt filter=noisy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(worktree, "add", ".gitattributes")
	git(worktree, "commit", "-q", "-m", "attributes")
	git(worktree, "push", "-q", "origin", "nairid/job_1")
	git(worktree, "config", "filter.noisy.clean", "sh -c 'echo ?? noise >&2; cat'")
	time.Sleep(1100 * time.Millisecond)
	now := time.Now()
	if err := os.Chtimes(filepath.Join(worktree, "tracked.txt"), now, now); err != nil {
		t.Fatal(err)
	}

	if got, err := WorkNotOnGitHub(worktree); err != nil || got != "" {
		t.Errorf("WorkNotOnGitHub with a filter that writes to stderr = %q, %v; want all on GitHub", got, err)
	}
}

func TestGetDefaultBranchWithTimeout_GivesUpLikeAFetch(t *testing.T) {
	clonePath, _, cleanup := setupTestGitRepoWithBareOrigin(t)
	defer cleanup()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	wrapper := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = remote ]; then exec sleep 30; fi\nexec \"" + realGit + "\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(wrapper, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", wrapper+string(os.PathListSeparator)+os.Getenv("PATH"))
	originalTimeout, originalWaitDelay := FetchOriginTimeout, FetchOriginWaitDelay
	FetchOriginTimeout, FetchOriginWaitDelay = 200*time.Millisecond, 300*time.Millisecond
	defer func() { FetchOriginTimeout, FetchOriginWaitDelay = originalTimeout, originalWaitDelay }()
	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return clonePath })

	start := time.Now()
	_, err = client.GetDefaultBranchWithTimeout()

	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("GetDefaultBranchWithTimeout of a remote that never answers = %v, want a time-out", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("GetDefaultBranchWithTimeout took %s, want it to give up after the fetch's time", elapsed)
	}
}
