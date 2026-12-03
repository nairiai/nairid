package usecases

import (
	"bytes"
	"log/slog"
	"os"
	"strings"
	"testing"

	"nairid/core/log"
	"nairid/models"
)

// A branch with a commit that is not on GitHub, left behind the way an agent leaves it when it
// switches its folder to another branch.
func (r *pushRuleRepo) branchWithAnUnpushedCommit(name string) {
	r.t.Helper()
	r.git(r.repo, "checkout", "-q", "-b", name)
	r.write(r.repo, "unpushed.txt", "only here\n")
	r.git(r.repo, "add", "unpushed.txt")
	r.git(r.repo, "commit", "-q", "-m", "not on GitHub")
	r.git(r.repo, "checkout", "-q", "main")
}

func (r *pushRuleRepo) requireBranchKept(name string) {
	r.t.Helper()
	r.git(r.repo, "cat-file", "-e", "refs/heads/"+name+":unpushed.txt")
}

func (r *pushRuleRepo) hasBranch(name string) bool {
	return r.git(r.repo, "branch", "--list", name) != ""
}

func TestStaleBranchCleanupKeepsABranchWithCommitsNotOnGitHub(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	r.branchWithAnUnpushedCommit("nairid/left-behind-20261202-120000")
	r.git(r.repo, "branch", "nairid/on-github-20261202-120000", "origin/main")

	if err := r.uc.CleanupStaleBranches(); err != nil {
		t.Fatalf("CleanupStaleBranches: %v", err)
	}

	r.requireBranchKept("nairid/left-behind-20261202-120000")
	if r.hasBranch("nairid/on-github-20261202-120000") {
		t.Errorf("a stale branch with nothing unsaved was not deleted")
	}
}

func TestEndOfJobCleanupKeepsABranchWithCommitsNotOnGitHub(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	branch, dir := r.jobDir("job folder")
	r.write(dir, "unpushed.txt", "only here\n")
	r.git(dir, "add", "unpushed.txt")
	r.git(dir, "commit", "-q", "-m", "not on GitHub")

	if err := r.uc.CleanupJobWorktree(dir, branch); err != nil {
		t.Fatalf("CleanupJobWorktree: %v", err)
	}

	r.requireBranchKept(branch)
}

func TestAnAbandonedJobKeepsABranchWithCommitsNotOnGitHub(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	r.branchWithAnUnpushedCommit("nairid/abandoned-20261202-120000")
	if err := r.uc.appState.UpdateJobData("j1", models.JobData{JobID: "j1", BranchName: "nairid/abandoned-20261202-120000"}); err != nil {
		t.Fatal(err)
	}

	if err := r.uc.AbandonJobAndCleanup("j1", "nairid/abandoned-20261202-120000"); err != nil {
		t.Fatalf("AbandonJobAndCleanup: %v", err)
	}

	r.requireBranchKept("nairid/abandoned-20261202-120000")
}

func TestDeletingABranchThatIsOnGitHubStillWorks(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	r.git(r.repo, "branch", "nairid/done-20261202-120000", "origin/main")

	if err := r.uc.gitClient.DeleteLocalBranch("nairid/done-20261202-120000"); err != nil {
		t.Fatalf("DeleteLocalBranch: %v", err)
	}
	if r.hasBranch("nairid/done-20261202-120000") {
		t.Errorf("the branch is still there")
	}
}

// The worktree pool deletes its branches through the same function.
func TestDeleteLocalBranchKeepsABranchWithCommitsNotOnGitHub(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	r.branchWithAnUnpushedCommit("nairid/pool-ready-1")

	if err := r.uc.gitClient.DeleteLocalBranch("nairid/pool-ready-1"); err == nil {
		t.Errorf("DeleteLocalBranch reported a deletion")
	}

	r.requireBranchKept("nairid/pool-ready-1")
}

// A kept branch is logged once per process, as a warning, not at every clean-up as an error.
func TestAKeptBranchIsLoggedOnceAndNotAsAnError(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	r.branchWithAnUnpushedCommit("nairid/logged-once-20261101-120000")
	var logged bytes.Buffer
	log.SetWriterWithLevel(&logged, slog.LevelInfo)
	t.Cleanup(func() { log.SetWriterWithLevel(os.Stdout, slog.Level(1000)) })

	for range 2 {
		if err := r.uc.CleanupStaleBranches(); err != nil {
			t.Fatalf("CleanupStaleBranches: %v", err)
		}
	}

	if n := strings.Count(logged.String(), "Keeping branch nairid/logged-once-20261101-120000"); n != 1 {
		t.Errorf("logged %d times, want once", n)
	}
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, "level=ERROR") && strings.Contains(line, "logged-once") {
			t.Errorf("logged as an error: %s", line)
		}
	}
	r.requireBranchKept("nairid/logged-once-20261101-120000")
}
