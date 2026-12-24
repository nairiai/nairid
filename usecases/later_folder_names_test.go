package usecases

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"nairid/models"
)

// These cover a rollback: a later release made worktrees and job folders under ~/.nairi_*, and this one runs again.

func (f cleanupHoldFixture) laterBase(t *testing.T) string {
	t.Helper()
	paths, err := f.gitUseCase.WorktreeBasePaths()
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 || paths[0] != f.base {
		t.Fatalf("WorktreeBasePaths = %q, want %s and the later one", paths, f.base)
	}
	return paths[1]
}

func (f cleanupHoldFixture) trackJob(t *testing.T, jobID, path, branch string) {
	t.Helper()
	if err := f.gitUseCase.appState.UpdateJobData(jobID, models.JobData{
		JobID: jobID, BranchName: branch, WorktreePath: path, Status: models.JobStatusInProgress,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupOrphanedWorktrees_InTheLaterFolder(t *testing.T) {
	f := newCleanupHoldFixture(t)
	spareHere, _ := f.addJobWorktree(t, "pool-here", "nairid/pool-ready-here")
	f.base = f.laterBase(t)
	_, liveWork := f.addJobWorktree(t, "job_live", "nairid/live")
	orphan, _ := f.addJobWorktree(t, "job_ended", "nairid/ended")
	spareThere, _ := f.addJobWorktree(t, "pool-there", "nairid/pool-ready-there")
	f.trackJob(t, "job_live", filepath.Join(f.base, "job_live"), "nairid/live")

	f.runAllCleanup(t)

	if !pathExists(liveWork) {
		t.Error("the work of a live job was deleted")
	}
	if !pathExists(spareHere) {
		t.Error("a spare worktree was taken from the pool")
	}
	for _, path := range []string{orphan, spareThere} {
		if pathExists(path) {
			t.Errorf("%s was kept", path)
		}
	}
}

// Seen under its second name, every live worktree would look like no job's and be deleted.
func TestCleanupOrphanedWorktrees_BothNamesAreOneFolder(t *testing.T) {
	f := newCleanupHoldFixture(t)
	later := f.laterBase(t)
	path, work := f.addJobWorktree(t, "job_live", "nairid/live")
	spare, _ := f.addJobWorktree(t, "pool-1", "nairid/pool-ready-1")
	f.trackJob(t, "job_live", path, "nairid/live")
	if err := os.MkdirAll(filepath.Dir(later), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.base, later); err != nil {
		t.Fatal(err)
	}

	f.runAllCleanup(t)

	for _, kept := range []string{work, spare} {
		if !pathExists(kept) {
			t.Errorf("%s was deleted", kept)
		}
	}
}

// moveToLaterRoot puts a job folder where a later release would have made it.
func (f *jobFoldersFixture) moveToLaterRoot(t *testing.T, folder string, repos []models.JobRepo) (string, []models.JobRepo) {
	t.Helper()
	moved := filepath.Join(f.home, ".nairi_jobs", "backend-bot", filepath.Base(folder))
	movedRepos := slices.Clone(repos)
	for i, repo := range repos {
		inside, err := filepath.Rel(folder, repo.WorktreePath)
		if err != nil {
			t.Fatal(err)
		}
		movedRepos[i].WorktreePath = filepath.Join(moved, inside)
		if err := os.MkdirAll(filepath.Dir(movedRepos[i].WorktreePath), 0o755); err != nil {
			t.Fatal(err)
		}
		f.git(repo.ClonePath, "worktree", "move", repo.WorktreePath, movedRepos[i].WorktreePath)
	}
	for _, name := range JobFolderFiles {
		if err := os.Rename(filepath.Join(folder, name), filepath.Join(moved, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	return moved, movedRepos
}

func TestJobFolders_InTheLaterRoot(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	inLaterRoot := func(jobID string) (string, []models.JobRepo) {
		folder, repos, done := f.makeJobFolder(t, folders, jobID)
		done()
		return f.moveToLaterRoot(t, folder, repos)
	}
	live, liveRepos := inLaterRoot("j_live")
	f.saveJob(t, "j_live", live, liveRepos)
	ended, endedRepos := inLaterRoot("j_ended")
	f.pushJobBranches(t, endedRepos)
	unsaved, unsavedRepos := inLaterRoot("j_unsaved")
	f.pushJobBranches(t, unsavedRepos)
	writeFileIn(t, filepath.Join(unsavedRepos[0].WorktreePath, "work.txt"), "not on GitHub")

	if err := folders.CleanupOrphanedJobFolders(); err != nil {
		t.Fatal(err)
	}
	if !pathExists(live) || !pathExists(unsaved) {
		t.Error("a live job's folder, or one with unsaved work, was deleted")
	}
	if pathExists(ended) {
		t.Error("the folder of an ended job was kept")
	}

	writeFileIn(t, filepath.Join(live, "notes.md"), "n")
	outside, err := f.useCase.FilesOutsideRepos(live, liveRepos)
	if err != nil || !slices.Equal(outside, []string{"notes.md"}) {
		t.Errorf("FilesOutsideRepos = %q (%v), want notes.md", outside, err)
	}
}

// In a person's own clone worktrees are forgotten by path, so the same job name in the other root must stay.
func TestJobFolders_ForgetsWorktreesOnlyInTheRootItCleaned(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	folders.personsClones = true
	folder, repos, done := f.makeJobFolder(t, folders, "j1")
	done()
	_, repos = f.moveToLaterRoot(t, folder, repos)

	for _, clone := range folders.clones {
		if err := folders.forgetJobWorktrees(clone, jobFoldersDirName, []string{"j1"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, repo := range repos {
		if !worktreeListedIn(t, repo.ClonePath, repo.WorktreePath) || !pathExists(repo.WorktreePath) {
			t.Errorf("the worktree of %s in the other root is gone", repo.Repo)
		}
	}
}
