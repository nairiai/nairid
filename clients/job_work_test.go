package clients

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func stashTestRepo(t *testing.T) (git func(args ...string) string, repo string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "test")
	t.Setenv("GIT_COMMITTER_NAME", "test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")
	repo = t.TempDir()
	git = func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "base")
	return git, repo
}

func writeTestFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Set-aside work is kept under nairid's own refs, one per owner, and found by the owner's id. The
// shared stash list stays as it was, so an agent's own `git stash pop` never picks it up.
func TestSetAsideWorkIsFoundByItsOwnerAndNotOnTheStashList(t *testing.T) {
	git, repo := stashTestRepo(t)
	client := NewGitClient()
	writeTestFile(t, repo, "own.txt", "the agent's own stash")
	git("stash", "push", "-q", "--include-untracked", "-m", "the agent's own")
	writeTestFile(t, repo, "job-a.txt", "a")
	if moved, err := client.SetAsideIn(repo, "job-a"); err != nil || !moved {
		t.Fatalf("moved %v, %v", moved, err)
	}
	writeTestFile(t, repo, "job-b.txt", "b")
	if _, err := client.SetAsideIn(repo, "job-b"); err != nil {
		t.Fatal(err)
	}
	if list := git("stash", "list", "--format=%gs"); !strings.HasSuffix(list, "the agent's own") || strings.Count(list, "\n") != 0 {
		t.Errorf("stash list is %q, want only the agent's own entry", list)
	}

	pieces, err := client.SetAsideWorkOf(repo, "job-a")
	if err != nil || len(pieces) != 1 {
		t.Fatalf("set-aside work of job a: %v, %v", pieces, err)
	}
	if err := client.PutBackIn(repo, pieces[0]); err != nil {
		t.Fatal(err)
	}
	if left, _ := client.SetAsideWorkOf(repo, "job-a"); len(left) != 1 {
		t.Errorf("the ref was dropped by the put-back itself: %v", left)
	}
	if err := client.ForgetSetAside(repo, pieces[0]); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(repo, "job-a.txt")); err != nil {
		t.Errorf("job a's file did not come back: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "job-b.txt")); err == nil {
		t.Errorf("job b's file came back too")
	}
	if left, _ := client.SetAsideWorkOf(repo, "job-a"); len(left) != 0 {
		t.Errorf("job a's ref is still there after it was forgotten: %v", left)
	}
	if left, _ := client.SetAsideWorkOf(repo, "job-b"); len(left) != 1 {
		t.Errorf("job b's work is gone: %v", left)
	}
}

func TestSetAsideWithNothingToMove(t *testing.T) {
	git, repo := stashTestRepo(t)
	moved, err := NewGitClient().SetAsideIn(repo, "job-a")
	if err != nil || moved {
		t.Fatalf("moved %v, %v; want nothing", moved, err)
	}
	if refs := git("for-each-ref", SetAsideRefs); refs != "" {
		t.Errorf("refs %q, want none", refs)
	}
}

func TestSetAsideWorkThatDoesNotGoBackCleanlyKeepsItsRef(t *testing.T) {
	_, repo := stashTestRepo(t)
	client := NewGitClient()
	writeTestFile(t, repo, "notes.txt", "from the job")
	if _, err := client.SetAsideIn(repo, "job-a"); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, repo, "notes.txt", "in the way")
	pieces, _ := client.SetAsideWorkOf(repo, "job-a")

	if err := client.PutBackIn(repo, pieces[0]); err == nil {
		t.Fatalf("want an error")
	}
	if left, _ := client.SetAsideWorkOf(repo, "job-a"); len(left) != 1 {
		t.Errorf("the ref is gone: %v", left)
	}
}

func TestFolderWorkSaysWhatIsNotOnGitHub(t *testing.T) {
	git, repo := stashTestRepo(t)
	remote := t.TempDir()
	cmd := exec.Command("git", "init", "-q", "--bare", "-b", "main", remote)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	git("remote", "add", "origin", remote)
	git("push", "-q", "-u", "origin", "main")
	client := NewGitClient()

	if work, err := client.FolderWorkIn(repo); err != nil || work.Unsaved() || work.Branch != "main" {
		t.Fatalf("clean folder: %+v, %v", work, err)
	}
	writeTestFile(t, repo, "fix.txt", "fix")
	if work, _ := client.FolderWorkIn(repo); !work.Dirty || work.Unpushed {
		t.Errorf("a new file: %+v, want dirty only", work)
	}
	git("add", "fix.txt")
	git("commit", "-q", "-m", "fix")
	if work, _ := client.FolderWorkIn(repo); work.Dirty || !work.Unpushed {
		t.Errorf("a commit not pushed: %+v, want unpushed only", work)
	}
	git("checkout", "-q", "-b", "fix/x")
	git("push", "-q", "origin", "fix/x")
	if work, _ := client.FolderWorkIn(repo); work.Unsaved() || work.Branch != "fix/x" {
		t.Errorf("a pushed branch: %+v", work)
	}
	git("checkout", "-q", "--detach")
	if work, _ := client.FolderWorkIn(repo); work.Branch != "" {
		t.Errorf("no branch: %+v", work)
	}
}

func fakeGHAnswering(t *testing.T, answer string) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\ncat <<'EOF'\n" + answer + "\nEOF\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestAPullRequestFromAForkIsNeverTheJobs(t *testing.T) {
	fakeGHAnswering(t, `[{"number":7,"url":"https://github.com/fork/api/pull/7","createdAt":"2026-12-02T10:00:00Z","isCrossRepository":true}]`)
	pullRequest, err := NewGitClient().OpenPullRequestOfBranch(t.TempDir(), "nairid/fix-login")
	if err != nil || pullRequest != nil {
		t.Fatalf("got %+v, %v; want none", pullRequest, err)
	}
}

func TestTheOpenPullRequestOfTheBranch(t *testing.T) {
	fakeGHAnswering(t, `[{"number":7,"url":"https://github.com/fork/api/pull/7","createdAt":"2026-12-02T10:00:00Z","isCrossRepository":true},`+
		`{"number":41,"url":"https://github.com/acme/api/pull/41","createdAt":"2026-12-02T11:00:00Z","isCrossRepository":false}]`)
	pullRequest, err := NewGitClient().OpenPullRequestOfBranch(t.TempDir(), "nairid/fix-login")
	if err != nil || pullRequest == nil || pullRequest.Number != 41 || pullRequest.URL != "https://github.com/acme/api/pull/41" {
		t.Fatalf("got %+v, %v; want #41", pullRequest, err)
	}
}

// The set-aside ref is written before anything leaves the folder: when it cannot be written, the
// files are still in the folder, and the stash list is not used.
func TestSetAsideThatCannotWriteItsRefLeavesTheFilesInTheFolder(t *testing.T) {
	git, repo := stashTestRepo(t)
	head := git("rev-parse", "HEAD")
	blocker := filepath.Join(repo, ".git", "refs", "nairid", "set-aside", "job-a")
	if err := os.MkdirAll(filepath.Dir(blocker), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Dir(blocker), "job-a", head+"\n")
	writeTestFile(t, repo, "draft.txt", "the job's draft")

	if _, err := NewGitClient().SetAsideIn(repo, "job-a"); err == nil {
		t.Fatalf("want an error")
	}

	if content, err := os.ReadFile(filepath.Join(repo, "draft.txt")); err != nil || string(content) != "the job's draft" {
		t.Errorf("the file left the folder: %q, %v", content, err)
	}
	if list := git("stash", "list"); list != "" {
		t.Errorf("stash list %q, want it untouched", list)
	}
}
