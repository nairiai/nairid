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

// Every folder of a repository shares one stash list, so an entry is found by its name, never by
// its place in the list.
func TestRestoreStashFindsTheEntryByItsName(t *testing.T) {
	git, repo := stashTestRepo(t)
	client := NewGitClient()
	writeTestFile(t, repo, "job-a.txt", "a")
	if err := client.StashWorkIn(repo, "work of job a"); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, repo, "job-b.txt", "b")
	if err := client.StashWorkIn(repo, "work of job b"); err != nil {
		t.Fatal(err)
	}

	found, err := client.RestoreStashIn(repo, "work of job a")

	if err != nil || !found {
		t.Fatalf("found %v, %v", found, err)
	}
	if _, err := os.Stat(filepath.Join(repo, "job-a.txt")); err != nil {
		t.Errorf("job a's file did not come back: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "job-b.txt")); err == nil {
		t.Errorf("job b's file came back too")
	}
	if list := git("stash", "list", "--format=%gs"); !strings.HasSuffix(list, "work of job b") || strings.Contains(list, "job a") {
		t.Errorf("stash list is %q, want only job b's entry", list)
	}
}

func TestRestoreStashWithNoEntryOfThatName(t *testing.T) {
	_, repo := stashTestRepo(t)
	found, err := NewGitClient().RestoreStashIn(repo, "work of job a")
	if err != nil || found {
		t.Fatalf("found %v, %v; want nothing", found, err)
	}
}

func TestAStashThatDoesNotGoBackCleanlyStaysOnTheList(t *testing.T) {
	git, repo := stashTestRepo(t)
	client := NewGitClient()
	writeTestFile(t, repo, "notes.txt", "from the job")
	if err := client.StashWorkIn(repo, "work of job a"); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, repo, "notes.txt", "in the way")

	found, err := client.RestoreStashIn(repo, "work of job a")

	if err == nil || !found {
		t.Fatalf("found %v, %v; want an error", found, err)
	}
	if list := git("stash", "list", "--format=%gs"); !strings.Contains(list, "work of job a") {
		t.Errorf("the entry is gone from the stash: %q", list)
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
