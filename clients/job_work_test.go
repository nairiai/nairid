package clients

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nairid/internal/testsupport"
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

func writeFileIn(t *testing.T, dir, name, content string) {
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
	writeFileIn(t, repo, "own.txt", "the agent's own stash")
	git("stash", "push", "-q", "--include-untracked", "-m", "the agent's own")
	writeFileIn(t, repo, "job-a.txt", "a")
	if moved, err := client.SetAsideIn(repo, "job-a"); err != nil || !moved {
		t.Fatalf("moved %v, %v", moved, err)
	}
	writeFileIn(t, repo, "job-b.txt", "b")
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
	writeFileIn(t, repo, "notes.txt", "from the job")
	if _, err := client.SetAsideIn(repo, "job-a"); err != nil {
		t.Fatal(err)
	}
	writeFileIn(t, repo, "notes.txt", "in the way")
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
	writeFileIn(t, repo, "fix.txt", "fix")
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
	testsupport.WriteScript(t, filepath.Join(bin, "gh"), script)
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
	writeFileIn(t, filepath.Dir(blocker), "job-a", head+"\n")
	writeFileIn(t, repo, "draft.txt", "the job's draft")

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

// The answer comes from the clone alone: the branch must be where origin's copy of it is and hold a commit made
// in a later second than the given time that the default branch does not, and the clone must know which branch
// is the default.
func TestPushedCommitWithWorkAfter(t *testing.T) {
	git, repo := stashTestRepo(t)
	remote := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", remote).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	git("remote", "add", "origin", remote)
	git("push", "-q", "-u", "origin", "main")
	t.Setenv("GIT_COMMITTER_DATE", "2020-01-01T00:00:00Z")
	git("checkout", "-q", "-b", "old")
	git("commit", "-q", "--allow-empty", "-m", "a person's commit")
	git("push", "-q", "-u", "origin", "old")
	t.Setenv("GIT_COMMITTER_DATE", "2026-12-01T00:00:00Z")
	git("checkout", "-q", "-b", "fix/x")
	git("commit", "-q", "--allow-empty", "-m", "the job's commit")
	git("push", "-q", "-u", "origin", "fix/x")
	jobsCommit := git("rev-parse", "HEAD")
	git("checkout", "-q", "-b", "ahead")
	git("push", "-q", "-u", "origin", "ahead")
	git("commit", "-q", "--allow-empty", "-m", "not pushed yet")
	git("checkout", "-q", "main")
	git("commit", "-q", "--allow-empty", "-m", "on the default branch")
	git("push", "-q", "origin", "main")
	git("checkout", "-q", "-b", "as-main")
	git("push", "-q", "-u", "origin", "as-main")
	git("checkout", "-q", "-b", "not-pushed")
	git("commit", "-q", "--allow-empty", "-m", "only here")
	client := NewGitClient()
	jobBegan := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	committed := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	if got := client.PushedCommitWithWorkAfterIn(repo, "fix/x", jobBegan); got != "" {
		t.Errorf("%q while the clone does not know origin's default branch", got)
	}
	git("remote", "set-head", "origin", "main")
	cases := []struct {
		branch string
		after  time.Time
		want   string
	}{
		{"fix/x", jobBegan, jobsCommit},
		{"fix/x", committed.Add(-time.Millisecond), jobsCommit},
		{"fix/x", committed, ""},
		{"fix/x", committed.Add(999 * time.Millisecond), ""},
		{"fix/x", jobBegan.Add(48 * time.Hour), ""},
		{"fix/x", time.Time{}, ""},
		{"ahead", jobBegan, ""},
		{"as-main", jobBegan, ""},
		{"old", jobBegan, ""},
		{"main", jobBegan, ""},
		{"MAIN", jobBegan, ""},
		{"not-pushed", jobBegan, ""},
		{"", jobBegan, ""},
	}
	for _, c := range cases {
		if got := client.PushedCommitWithWorkAfterIn(repo, c.branch, c.after); got != c.want {
			t.Errorf("branch %q after %v: %q, want %q", c.branch, c.after, got, c.want)
		}
	}
}

// Origin is asked for exactly the branch named; a branch it does not have is "", and a remote that cannot be
// reached is an error.
func TestBranchCommitOnOrigin(t *testing.T) {
	git, repo := stashTestRepo(t)
	remote := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", remote).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	git("remote", "add", "origin", remote)
	git("checkout", "-q", "-b", "fix/x")
	git("push", "-q", "origin", "fix/x")
	commit := git("rev-parse", "HEAD")
	client := NewGitClient()

	for branch, want := range map[string]string{"fix/x": commit, "x": "", "gone": ""} {
		if got, err := client.BranchCommitOnOriginWithin(context.Background(), repo, branch); err != nil || got != want {
			t.Errorf("branch %q: %q, %v; want %q", branch, got, err, want)
		}
	}
	git("remote", "set-url", "origin", filepath.Join(remote, "missing"))
	if got, err := client.BranchCommitOnOriginWithin(context.Background(), repo, "fix/x"); err == nil {
		t.Errorf("an unreachable origin gave %q and no error", got)
	}
}

// Any PR of the branch in this repository counts, whatever its state; a fork's PR does not.
func TestBranchHasPullRequest(t *testing.T) {
	cases := []struct {
		answer string
		want   bool
	}{
		{`[]`, false},
		{`[{"number":7,"isCrossRepository":true}]`, false},
		{`[{"number":41,"isCrossRepository":false}]`, true},
	}
	for _, c := range cases {
		fakeGHAnswering(t, c.answer)
		if got, err := NewGitClient().BranchHasPullRequestWithin(context.Background(), t.TempDir(), "nairid/fix-login"); err != nil || got != c.want {
			t.Errorf("gh answered %s: %v, %v; want %v", c.answer, got, err, c.want)
		}
	}
	bin := t.TempDir()
	testsupport.WriteScript(t, filepath.Join(bin, "gh"), "#!/bin/sh\necho \"$*\" > '"+filepath.Join(bin, "args")+"'\necho 'HTTP 502' >&2\nexit 1\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if got, err := NewGitClient().BranchHasPullRequestWithin(context.Background(), t.TempDir(), "nairid/fix-login"); err == nil {
		t.Errorf("a failing gh gave %v and no error", got)
	}
	if args, _ := os.ReadFile(filepath.Join(bin, "args")); !strings.Contains(string(args), "--head=nairid/fix-login --state=all") {
		t.Errorf("gh was asked %q, want every state of the branch", args)
	}
}
