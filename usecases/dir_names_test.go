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

// These cover an upgrade: an older release made worktrees and job folders under ~/.eksec_*, and jobs still use them.

func TestDirNames_InUse(t *testing.T) {
	names := dirNames{old: ".eksec_x", new: ".nairi_x"}
	for name, tt := range map[string]struct {
		setUp func(t *testing.T, home string)
		want  string
	}{
		"fresh":      {func(*testing.T, string) {}, names.new},
		"old folder": {func(t *testing.T, home string) { writeFileIn(t, filepath.Join(home, names.old, "a", "j", "f"), "") }, names.new},
		"old name is a link": {func(t *testing.T, home string) {
			replaceWithNewLink(t, filepath.Join(home, names.old), t.TempDir())
		}, names.old},
		"the agent's folder in it is a link": {func(t *testing.T, home string) {
			replaceWithNewLink(t, filepath.Join(home, names.old, "a"), t.TempDir())
		}, names.old},
		"the new name is a link": {func(t *testing.T, home string) {
			replaceWithNewLink(t, filepath.Join(home, names.new), t.TempDir())
		}, names.old},
		"the agent's folder in the new one is a link to another agent's": {func(t *testing.T, home string) {
			replaceWithNewLink(t, filepath.Join(home, names.new, "a"), filepath.Join(home, names.new, "b"))
		}, names.old},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			tt.setUp(t, home)
			if inUse, other := names.inUse(home, "a"); inUse != tt.want || other == inUse {
				t.Errorf("inUse = %s, other = %s, want %s in use", inUse, other, tt.want)
			}
		})
	}
}

// A follow-up the lost state forgot starts as a new conversation, also when its worktree is in the old folder.
func TestClearExistingWorktree_InTheOldFolder(t *testing.T) {
	f := newCleanupHoldFixture(t)
	f.base = f.oldBase(t)
	path, _ := f.addJobWorktree(t, "job_1", "nairid/old")
	if err := f.gitUseCase.clearExistingWorktree("job_1", path); err != nil {
		t.Fatal(err)
	}
	if pathExists(path) {
		t.Error("the old worktree of the restarted job was kept beside the new one")
	}
}

func (f cleanupHoldFixture) oldBase(t *testing.T) string {
	t.Helper()
	old := filepath.Join(filepath.Dir(f.base), ".eksec_worktrees")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	return old
}

func (f cleanupHoldFixture) trackJob(t *testing.T, jobID, path, branch string) {
	t.Helper()
	if err := f.gitUseCase.appState.UpdateJobData(jobID, models.JobData{
		JobID: jobID, BranchName: branch, WorktreePath: path, Status: models.JobStatusInProgress,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupOrphanedWorktrees_InTheOldFolder(t *testing.T) {
	f := newCleanupHoldFixture(t)
	spareHere, _ := f.addJobWorktree(t, "pool-here", "nairid/pool-ready-here")
	f.base = f.oldBase(t)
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
	for _, linked := range []string{".eksec_worktrees", ".nairi_worktrees"} {
		for _, saved := range []string{".eksec_worktrees", ".nairi_worktrees"} {
			t.Run(linked+" is a link, the job is saved in "+saved, func(t *testing.T) {
				f := newCleanupHoldFixture(t)
				home := filepath.Dir(f.base)
				path, work := f.addJobWorktree(t, "job_live", "nairid/live")
				spare, _ := f.addJobWorktree(t, "pool-1", "nairid/pool-ready-1")
				f.trackJob(t, "job_live", filepath.Join(home, saved, filepath.Base(path)), "nairid/live")
				old := filepath.Join(home, ".eksec_worktrees")
				if linked == ".nairi_worktrees" {
					if err := os.Rename(f.base, old); err != nil {
						t.Fatal(err)
					}
					replaceWithNewLink(t, f.base, old)
					f.repairWorktrees(t, old)
				} else {
					replaceWithNewLink(t, old, f.base)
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

// Agent a must not clean up agent b's worktrees through a link under the name not in use: b's jobs are not in a's
// state.
func TestCleanupOrphanedWorktrees_OtherFolderLinksToAnotherAgent(t *testing.T) {
	for name, link := range map[string]func(home string) (string, string){
		"the agent's folder": func(home string) (string, string) {
			return filepath.Join(home, ".nairi_worktrees", "a"), filepath.Join(home, ".nairi_worktrees", "b")
		},
		"the folder above": func(home string) (string, string) {
			return filepath.Join(home, ".nairi_worktrees"), filepath.Join(home, "elsewhere")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCleanupHoldFixture(t)
			home := filepath.Dir(f.base)
			f.gitUseCase.SetNamespace("a")
			if err := os.RemoveAll(f.base); err != nil {
				t.Fatal(err)
			}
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
		for _, dirName := range []string{".nairi_worktrees", ".eksec_worktrees"} {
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

// moveToOldRoot puts a job folder where an older release would have made it.
func (f *jobFoldersFixture) moveToOldRoot(t *testing.T, folder string, repos []models.JobRepo) (string, []models.JobRepo) {
	t.Helper()
	moved := filepath.Join(f.home, ".eksec_jobs", "backend-bot", filepath.Base(folder))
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

func TestJobFolders_InTheOldRoot(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	inOldRoot := func(jobID string) (string, []models.JobRepo) {
		folder, repos, done := f.makeJobFolder(t, folders, jobID)
		done()
		return f.moveToOldRoot(t, folder, repos)
	}
	live, liveRepos := inOldRoot("j_live")
	f.saveJob(t, "j_live", live, liveRepos)
	ended, endedRepos := inOldRoot("j_ended")
	f.pushJobBranches(t, endedRepos)
	unsaved, unsavedRepos := inOldRoot("j_unsaved")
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
	_, repos = f.moveToOldRoot(t, folder, repos)

	for _, clone := range folders.clones {
		if err := folders.forgetJobWorktrees(clone, folders.dirName, []string{"j1"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, repo := range repos {
		if !worktreeListedIn(t, repo.ClonePath, repo.WorktreePath) || !pathExists(repo.WorktreePath) {
			t.Errorf("the worktree of %s in the other root is gone", repo.Repo)
		}
	}
}
