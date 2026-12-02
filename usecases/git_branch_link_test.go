package usecases

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nairid/clients"
	"nairid/models"
)

// jobFolderRepo is a clone of a bare remote, set up the way nairid runs with several jobs at a time.
type jobFolderRepo struct {
	git       func(dir string, args ...string) string
	remote    string
	repo      string
	gitClient *clients.GitClient
	useCase   *GitUseCase
}

func newJobFolderRepo(t *testing.T) *jobFolderRepo {
	git := isolatedGit(t)
	r := &jobFolderRepo{git: git, remote: t.TempDir(), repo: t.TempDir()}
	git(r.remote, "init", "-q", "--bare", "-b", "main")
	git(r.repo, "init", "-q", "-b", "main")
	git(r.repo, "commit", "-q", "--allow-empty", "-m", "base")
	git(r.repo, "remote", "add", "origin", r.remote)
	git(r.repo, "push", "-q", "-u", "origin", "main")

	r.gitClient = clients.NewGitClient()
	r.gitClient.SetRepoPathProvider(func() string { return r.repo })
	appState := models.NewAppState("agent", filepath.Join(t.TempDir(), "state.json"))
	appState.SetRepositoryContext(&models.RepositoryContext{IsRepoMode: true, RepoPath: r.repo})
	r.useCase = NewGitUseCase(r.gitClient, nil, appState)
	return r
}

// pushToRemote commits a new file on branch from a second clone, the way a person or GitHub would.
func (r *jobFolderRepo) pushToRemote(t *testing.T, branch, name string) string {
	t.Helper()
	other := t.TempDir()
	r.git("", "clone", "-q", r.remote, other)
	if r.git(other, "ls-remote", "--heads", "origin", branch) == "" {
		r.git(other, "checkout", "-q", "-b", branch)
	} else {
		r.git(other, "checkout", "-q", branch)
	}
	sha := r.commit(t, other, name)
	r.git(other, "push", "-q", "origin", branch)
	return sha
}

func (r *jobFolderRepo) commit(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
		t.Fatal(err)
	}
	r.git(dir, "add", name)
	r.git(dir, "commit", "-q", "-m", "add "+name)
	return r.git(dir, "rev-parse", "HEAD")
}

func (r *jobFolderRepo) newJobFolder(t *testing.T, branch string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "job")
	if err := r.gitClient.CreateWorktree(path, branch, "origin/main"); err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	return path
}

// oldJobFolder makes the job folder the way nairid 0.0.142 made it: its branch follows origin/main.
func (r *jobFolderRepo) oldJobFolder(t *testing.T, branch string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "old-job")
	r.git(r.repo, "worktree", "add", "-q", path, "-b", branch, "origin/main")
	if upstream := r.upstreamOf(branch); upstream != "origin/main" {
		t.Fatalf("old-style branch follows %q, want origin/main", upstream)
	}
	return path
}

func (r *jobFolderRepo) upstreamOf(branch string) string {
	return r.git(r.repo, "for-each-ref", "--format=%(upstream:short)", "refs/heads/"+branch)
}

func (r *jobFolderRepo) head(dir string) string {
	return r.git(dir, "rev-parse", "HEAD")
}

func TestPrepareWorktreeForJob_AJobFromTheOldVersionLosesItsLinkToMainAndMovesToTheNewestMain(t *testing.T) {
	r := newJobFolderRepo(t)
	r.useCase.SetWorktreePool(NewWorktreePool(r.gitClient, t.TempDir(), 1))
	job := r.oldJobFolder(t, "nairid/old")
	newMain := r.pushToRemote(t, "main", "main.txt")

	if err := r.useCase.PrepareWorktreeForJob(job, "nairid/old"); err != nil {
		t.Fatalf("PrepareWorktreeForJob: %v", err)
	}
	if upstream := r.upstreamOf("nairid/old"); upstream != "" {
		t.Errorf("the job's branch still follows %q", upstream)
	}
	if head := r.head(job); head != newMain {
		t.Errorf("HEAD = %s, want the newest main %s, as the old pull gave it", head, newMain)
	}

	if err := r.useCase.PrepareWorktreeForJob(job, "nairid/old"); err != nil {
		t.Fatalf("the next turn, with the link already gone: %v", err)
	}
}

func TestPrepareWorktreeForJob_AnUntouchedJobMovesToTheNewestMain(t *testing.T) {
	r := newJobFolderRepo(t)
	job := r.newJobFolder(t, "nairid/job")
	newMain := r.pushToRemote(t, "main", "main.txt")

	if err := r.useCase.PrepareWorktreeForJob(job, "nairid/job"); err != nil {
		t.Fatalf("PrepareWorktreeForJob: %v", err)
	}
	if head := r.head(job); head != newMain {
		t.Errorf("HEAD = %s, want the newest main %s", head, newMain)
	}
	if upstream := r.upstreamOf("nairid/job"); upstream != "" {
		t.Errorf("moving forward gave the job's branch the link %q", upstream)
	}
}

func TestPrepareWorktreeForJob_AJobWithCommitsOfItsOwnStaysWhereItIs(t *testing.T) {
	for _, old := range []bool{false, true} {
		r := newJobFolderRepo(t)
		var job string
		if old {
			job = r.oldJobFolder(t, "nairid/job")
		} else {
			job = r.newJobFolder(t, "nairid/job")
		}
		own := r.commit(t, job, "agent.txt")
		r.pushToRemote(t, "main", "main.txt")

		if err := r.useCase.PrepareWorktreeForJob(job, "nairid/job"); err != nil {
			t.Fatalf("old=%v: PrepareWorktreeForJob: %v", old, err)
		}
		if head := r.head(job); head != own {
			t.Errorf("old=%v: HEAD = %s, want the job's own commit %s untouched", old, head, own)
		}
	}
}

func TestPrepareWorktreeForJob_AJobFolderThatIsNotCleanStaysWhereItIs(t *testing.T) {
	r := newJobFolderRepo(t)
	job := r.newJobFolder(t, "nairid/job")
	before := r.head(job)
	if err := os.WriteFile(filepath.Join(job, "notes.txt"), []byte("draft"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.pushToRemote(t, "main", "main.txt")

	if err := r.useCase.PrepareWorktreeForJob(job, "nairid/job"); err != nil {
		t.Fatalf("PrepareWorktreeForJob: %v", err)
	}
	if head := r.head(job); head != before {
		t.Errorf("HEAD moved from %s to %s", before, head)
	}
	if _, err := os.Stat(filepath.Join(job, "notes.txt")); err != nil {
		t.Errorf("the untracked file is gone: %v", err)
	}
}

func TestPrepareWorktreeForJob_APushedJobKeepsItsLinkAndStaysWhereItIs(t *testing.T) {
	r := newJobFolderRepo(t)
	job := r.newJobFolder(t, "nairid/job")
	r.git(job, "push", "-q", "-u", "origin", "nairid/job")
	before := r.head(job)
	r.pushToRemote(t, "main", "main.txt")

	if err := r.useCase.PrepareWorktreeForJob(job, "nairid/job"); err != nil {
		t.Fatalf("PrepareWorktreeForJob: %v", err)
	}
	if upstream := r.upstreamOf("nairid/job"); upstream != "origin/nairid/job" {
		t.Errorf("the job's branch follows %q, want origin/nairid/job", upstream)
	}
	if head := r.head(job); head != before {
		t.Errorf("HEAD moved from %s to %s", before, head)
	}
}

func TestPrepareWorktreeForJob_ALinkToABranchOtherThanMainStays(t *testing.T) {
	r := newJobFolderRepo(t)
	r.pushToRemote(t, "feature", "feature.txt")
	r.git(r.repo, "fetch", "-q", "origin")
	job := filepath.Join(t.TempDir(), "job")
	r.git(r.repo, "worktree", "add", "-q", "--track", "-b", "fix", job, "origin/feature")
	advanced := r.pushToRemote(t, "feature", "feature-2.txt")

	if err := r.useCase.PrepareWorktreeForJob(job, "fix"); err != nil {
		t.Fatalf("PrepareWorktreeForJob: %v", err)
	}
	if upstream := r.upstreamOf("fix"); upstream != "origin/feature" {
		t.Errorf("fix follows %q, want origin/feature", upstream)
	}
	if head := r.head(job); head != advanced {
		t.Errorf("HEAD = %s, want origin/feature's new commit %s", head, advanced)
	}
}

func TestPrepareWorktreeForJob_AFolderOnAnotherBranchStaysWhereItIs(t *testing.T) {
	r := newJobFolderRepo(t)
	job := r.newJobFolder(t, "nairid/job")
	r.git(job, "checkout", "-q", "-b", "scratch")
	before := r.head(job)
	r.pushToRemote(t, "main", "main.txt")

	if err := r.useCase.PrepareWorktreeForJob(job, "nairid/job"); err != nil {
		t.Fatalf("PrepareWorktreeForJob: %v", err)
	}
	if head := r.head(job); head != before {
		t.Errorf("HEAD of the other branch moved from %s to %s", before, head)
	}
}

func TestPrepareWorktreeForJob_WhenGitRefusesTheMoveTheFolderStaysAndTheTurnGoesOn(t *testing.T) {
	r := newJobFolderRepo(t)
	job := r.newJobFolder(t, "nairid/job")
	before := r.head(job)
	lock := filepath.Join(r.git(job, "rev-parse", "--absolute-git-dir"), "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(lock) })
	r.pushToRemote(t, "main", "main.txt")

	if err := r.useCase.PrepareWorktreeForJob(job, "nairid/job"); err != nil {
		t.Fatalf("PrepareWorktreeForJob: %v", err)
	}
	if head := r.head(job); head != before {
		t.Errorf("HEAD moved from %s to %s although git refused", before, head)
	}
}

func TestSwitchToJobBranch_WithOneJobAtATimeAJobStaysWhereItStarted(t *testing.T) {
	r := newJobFolderRepo(t)
	r.git(r.repo, "checkout", "-q", "-b", "nairid/job")
	started := r.head(r.repo)
	r.git(r.repo, "checkout", "-q", "main")
	newMain := r.pushToRemote(t, "main", "main.txt")

	if err := r.useCase.SwitchToJobBranch("nairid/job"); err != nil {
		t.Fatalf("SwitchToJobBranch: %v", err)
	}
	if err := r.useCase.PullLatestChanges(); err != nil {
		t.Fatalf("PullLatestChanges: %v", err)
	}
	if head := r.head(r.repo); head != started {
		t.Errorf("the job's branch moved from %s to %s", started, head)
	}
	if main := r.git(r.repo, "rev-parse", "main"); main != newMain {
		t.Errorf("local main = %s, want it pulled to %s as before", main, newMain)
	}
}

func TestWorktreePool_APoolBranchFollowsNoBranchAndAnOldOneLosesItsLinkToMain(t *testing.T) {
	r := newJobFolderRepo(t)
	base := t.TempDir()

	oldPool := filepath.Join(base, "pool-old1")
	r.git(r.repo, "worktree", "add", "-q", oldPool, "-b", "nairid/pool-ready-old1", "origin/main")
	pool := NewWorktreePool(r.gitClient, base, 2)
	if err := pool.ReclaimOrphanedPoolWorktrees(); err != nil {
		t.Fatalf("ReclaimOrphanedPoolWorktrees: %v", err)
	}
	if pool.GetPoolSize() != 1 {
		t.Fatalf("pool size = %d, want the old folder reclaimed", pool.GetPoolSize())
	}
	if upstream := r.upstreamOf("nairid/pool-ready-old1"); upstream != "" {
		t.Errorf("the reclaimed pool branch still follows %q", upstream)
	}

	pool.fillToTarget(context.Background())
	if pool.GetPoolSize() != 2 {
		t.Fatalf("pool size = %d, want 2", pool.GetPoolSize())
	}
	for _, jobID := range []string{"job_a", "job_b"} {
		if _, err := pool.Acquire(jobID, "nairid/"+jobID); err != nil {
			t.Fatalf("Acquire %s: %v", jobID, err)
		}
		if upstream := r.upstreamOf("nairid/" + jobID); upstream != "" {
			t.Errorf("job branch nairid/%s from the pool follows %q", jobID, upstream)
		}
	}
}

func TestPrepareWorktreeForJob_AJobWithNoLinkAndUncommittedFilesDoesNotAskOriginForTheDefaultBranch(t *testing.T) {
	r := newJobFolderRepo(t)
	job := r.newJobFolder(t, "nairid/job")
	if err := os.WriteFile(filepath.Join(job, "notes.txt"), []byte("draft"), 0o644); err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(t.TempDir(), "trace")
	t.Setenv("GIT_TRACE", trace)

	if err := r.useCase.PrepareWorktreeForJob(job, "nairid/job"); err != nil {
		t.Fatalf("PrepareWorktreeForJob: %v", err)
	}
	commands, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(commands), "git remote show") {
		t.Error("the turn asked origin for its default branch although nothing needed it")
	}
}

func TestWorktreePool_AnOldPoolFolderIsReclaimedWhenOriginCannotBeReached(t *testing.T) {
	r := newJobFolderRepo(t)
	base := t.TempDir()
	oldPool := filepath.Join(base, "pool-old1")
	r.git(r.repo, "worktree", "add", "-q", oldPool, "-b", "nairid/pool-ready-old1", "origin/main")
	r.git(r.repo, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone"))

	pool := NewWorktreePool(r.gitClient, base, 1)
	if err := pool.ReclaimOrphanedPoolWorktrees(); err != nil {
		t.Fatalf("ReclaimOrphanedPoolWorktrees: %v", err)
	}
	if pool.GetPoolSize() != 1 {
		t.Fatalf("pool size = %d, want the old folder reclaimed", pool.GetPoolSize())
	}
	if upstream := r.upstreamOf("nairid/pool-ready-old1"); upstream != "" {
		t.Errorf("the reclaimed pool branch still follows %q", upstream)
	}
}
