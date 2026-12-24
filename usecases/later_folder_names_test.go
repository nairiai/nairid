package usecases

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nairid/models"
)

// These cover a rollback: a later release made worktrees and job folders under ~/.nairi_*, and this one runs again.

func (f cleanupHoldFixture) laterBase(t *testing.T) string {
	t.Helper()
	later := filepath.Join(filepath.Dir(f.base), ".nairi_worktrees")
	if err := os.MkdirAll(later, 0o755); err != nil {
		t.Fatal(err)
	}
	return later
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

// Seen under its other name, every live worktree would look like no job's and be deleted.
func TestCleanupOrphanedWorktrees_BothNamesAreOneFolder(t *testing.T) {
	for _, linked := range []string{".nairi_worktrees", ".eksec_worktrees"} {
		for _, saved := range []string{".nairi_worktrees", ".eksec_worktrees"} {
			t.Run(linked+" is a link, the job is saved in "+saved, func(t *testing.T) {
				f := newCleanupHoldFixture(t)
				home := filepath.Dir(f.base)
				path, work := f.addJobWorktree(t, "job_live", "nairid/live")
				spare, _ := f.addJobWorktree(t, "pool-1", "nairid/pool-ready-1")
				f.trackJob(t, "job_live", filepath.Join(home, saved, filepath.Base(path)), "nairid/live")
				later := filepath.Join(home, ".nairi_worktrees")
				if linked == ".eksec_worktrees" {
					if err := os.Rename(f.base, later); err != nil {
						t.Fatal(err)
					}
					replaceWithNewLink(t, f.base, later)
					f.repairWorktrees(t, later)
				} else {
					replaceWithNewLink(t, later, f.base)
				}

				f.runAllCleanup(t)

				for _, kept := range []string{work, spare} {
					if !pathExists(kept) {
						t.Errorf("%s was deleted", kept)
					}
				}
			})
		}
	}
}

func replaceWithNewLink(t *testing.T, path, target string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func (f cleanupHoldFixture) repairWorktrees(t *testing.T, base string) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(base, "*"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", append([]string{"worktree", "repair"}, paths...)...)
	cmd.Dir = f.mainRepo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git worktree repair: %v: %s", err, out)
	}
}

// Agent a must not clean up agent b's worktrees through a link in the later folder: b's jobs are not in a's state.
func TestCleanupOrphanedWorktrees_LaterFolderLinksToAnotherAgent(t *testing.T) {
	for name, link := range map[string]func(home string) (string, string){
		"the agent's folder": func(home string) (string, string) {
			return filepath.Join(home, ".nairi_worktrees", "a"), filepath.Join(home, ".eksec_worktrees", "b")
		},
		"the folder above": func(home string) (string, string) {
			return filepath.Join(home, ".nairi_worktrees"), filepath.Join(home, "elsewhere")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCleanupHoldFixture(t)
			home := filepath.Dir(f.base)
			f.gitUseCase.SetNamespace("a")
			path, target := link(home)
			othersJob := filepath.Join(target, "job_b")
			if name == "the folder above" {
				othersJob = filepath.Join(target, "a", "job_b")
			}
			writeFileIn(t, filepath.Join(othersJob, "work.txt"), "b's work")
			replaceWithNewLink(t, path, target)

			f.runAllCleanup(t)

			if !pathExists(filepath.Join(othersJob, "work.txt")) {
				t.Error("another agent's work was deleted")
			}
		})
	}
}

// git writes such links with worktree.useRelativePaths. They count from the worktree's place on disk, not from
// where nairid runs nor from the path it was reached by.
func TestCleanupStaleJobWorktrees_KeepsAWorktreeWithARelativeLink(t *testing.T) {
	for _, homeIsALink := range []bool{false, true} {
		for _, dirName := range []string{".eksec_worktrees", ".nairi_worktrees"} {
			t.Run(fmt.Sprintf("%s, home is a link: %v", dirName, homeIsALink), func(t *testing.T) {
				f := newCleanupHoldFixture(t)
				home := filepath.Dir(f.base)
				if homeIsALink {
					link := filepath.Join(t.TempDir(), "some", "deeper", "place", "home")
					replaceWithNewLink(t, link, home)
					t.Setenv("HOME", link)
					home = link
				}
				f.base = filepath.Join(home, dirName)
				if err := os.MkdirAll(f.base, 0o755); err != nil {
					t.Fatal(err)
				}
				path, work := f.addJobWorktree(t, "job_live", "nairid/live")
				makeGitLinkRelative(t, path)

				if err := f.gitUseCase.CleanupStaleJobWorktrees(); err != nil {
					t.Fatal(err)
				}
				if !pathExists(work) {
					t.Error("the work was deleted")
				}
			})
		}
	}
}

func makeGitLinkRelative(t *testing.T, worktree string) {
	t.Helper()
	link := filepath.Join(worktree, ".git")
	content, err := os.ReadFile(link)
	if err != nil {
		t.Fatal(err)
	}
	realPath, err := filepath.EvalSymlinks(worktree)
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(realPath, strings.TrimSpace(strings.TrimPrefix(string(content), "gitdir: ")))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, []byte("gitdir: "+relative+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", worktree, "status").CombinedOutput(); err != nil {
		t.Fatalf("git does not accept the relative link: %v: %s", err, out)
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
