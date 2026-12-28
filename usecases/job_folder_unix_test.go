//go:build !windows

package usecases

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"nairid/models"
)

func TestCleanupOrphanedJobFolders_NeverWaitsOnAFIFO(t *testing.T) {
	for _, tc := range []struct {
		where   string
		fifo    func(f *jobFoldersFixture, folder string, repos []models.JobRepo) string
		keepJob bool
	}{
		{".nairi_jobs", func(f *jobFoldersFixture, _ string, _ []models.JobRepo) string {
			return filepath.Join(f.home, ".nairi_jobs")
		}, false},
		{"the root", func(f *jobFoldersFixture, _ string, _ []models.JobRepo) string { return f.root() }, false},
		{"a job folder", func(f *jobFoldersFixture, _ string, _ []models.JobRepo) string {
			return filepath.Join(f.root(), "job_2")
		}, false},
		{"an owner folder", func(_ *jobFoldersFixture, folder string, _ []models.JobRepo) string {
			return filepath.Join(folder, "acme")
		}, true},
		{"a repo folder", func(_ *jobFoldersFixture, _ string, repos []models.JobRepo) string {
			return repos[1].WorktreePath
		}, true},
	} {
		t.Run(tc.where, func(t *testing.T) {
			f := newJobFoldersFixture(t)
			folders := f.jobFolders(t)
			folder, repos, done := f.makeJobFolder(t, folders, "job_1")
			f.pushJobBranches(t, repos)
			done()
			fifo := tc.fifo(f, folder, repos)
			if err := os.Rename(fifo, fifo+".moved"); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(fifo, 0o644); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = os.Remove(fifo)
				_ = os.Rename(fifo+".moved", fifo)
			})

			finished := make(chan error, 1)
			go func() { finished <- folders.CleanupOrphanedJobFolders() }()
			select {
			case <-finished: //nolint:errcheck // only that it returns matters here
			case <-time.After(10 * time.Second):
				if w, err := os.OpenFile(fifo, os.O_WRONLY, 0); err == nil {
					_ = w.Close()
				}
				t.Fatalf("the clean-up waited on a FIFO in place of %s", tc.where)
			}

			if tc.keepJob && !pathExists(folder) {
				t.Errorf("the clean-up removed a job folder with a FIFO in place of %s", tc.where)
			}
			if info, err := os.Lstat(fifo); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
				t.Errorf("the FIFO in place of %s is gone", tc.where)
			}
		})
	}
}

func TestOpenJobsRoot_FollowsNoLinkPutInPlaceOfALevelAfterItWasChecked(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	_, repos, done := f.makeJobFolder(t, folders, "job_1")
	f.pushJobBranches(t, repos)
	done()
	jobs := filepath.Join(f.home, ".nairi_jobs")
	elsewhere := filepath.Join(f.home, "elsewhere")
	victim := filepath.Join(elsewhere, "backend-bot", "job_v", "victim.txt")
	writeFileIn(t, victim, "the user's file")
	swap := func() {
		if err := os.Rename(jobs, jobs+".real"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, jobs); err != nil {
			t.Fatal(err)
		}
	}
	unswap := func() {
		_ = os.Remove(jobs)
		_ = os.Rename(jobs+".real", jobs)
	}

	resolvedHome, err := filepath.EvalSymlinks(f.home)
	if err != nil {
		t.Fatal(err)
	}
	home, err := openDir(resolvedHome)
	if err != nil {
		t.Fatal(err)
	}
	swap()
	if opened, err := openDirIn(home, ".nairi_jobs"); err == nil {
		_ = opened.Close()
		t.Error("the walk opened .nairi_jobs after it became a link")
	}
	_ = home.Close()
	unswap()

	root, rootPath, err := folders.openJobsRoot()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	swap()
	defer unswap()
	if err := removeJobFolderIn(root, rootPath, "job_v"); err != nil {
		t.Fatal(err)
	}
	if !pathExists(victim) {
		t.Error("a removal through an opened root followed a link put in place of .nairi_jobs since")
	}
}

func TestOpenCheckedDir_RefusesALinkPutInPlaceBetweenTheCheckAndTheOpen(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	_, _, done := f.makeJobFolder(t, folders, "job_1")
	done()
	resolvedHome, err := filepath.EvalSymlinks(f.home)
	if err != nil {
		t.Fatal(err)
	}
	home, err := openDir(resolvedHome)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = home.Close() }()
	jobs := filepath.Join(f.home, ".nairi_jobs")
	elsewhere := filepath.Join(f.home, "elsewhere")
	writeFileIn(t, filepath.Join(elsewhere, "backend-bot", "job_v", "victim.txt"), "the user's file")

	checked, err := home.Lstat(".nairi_jobs")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(jobs, jobs+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("elsewhere", jobs); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = os.Remove(jobs)
		_ = os.Rename(jobs+".real", jobs)
	}()

	opened, err := openCheckedDir(".nairi_jobs", checked, func(dirOnly string) (*os.Root, error) {
		return home.OpenRoot(".nairi_jobs" + dirOnly)
	})
	if err == nil {
		_ = opened.Close()
		t.Error("the walk opened the folder a link put in place of .nairi_jobs after it was checked")
	}
}

func TestCleanupOrphanedJobFolders_DecidesAgainAfterTheLook(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	folder, repos, done := f.makeJobFolder(t, folders, "job_1")
	f.pushJobBranches(t, repos)
	done()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	marks := t.TempDir()
	looking, goOn := filepath.Join(marks, "looking"), filepath.Join(marks, "go-on")
	writeFileIn(t, filepath.Join(marks, "bin", "git"), "#!/bin/sh\n"+
		"case \" $* \" in *\" rev-list \"*) touch '"+looking+"'; while [ ! -e '"+goOn+"' ]; do sleep 0.01; done ;; esac\n"+
		"exec '"+realGit+"' \"$@\"\n")
	if err := os.Chmod(filepath.Join(marks, "bin", "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { writeFileIn(t, goOn, "") })
	t.Setenv("PATH", filepath.Join(marks, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))

	finished := make(chan error, 1)
	go func() { finished <- folders.CleanupOrphanedJobFolders() }()
	for deadline := time.Now().Add(time.Minute); !pathExists(looking); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the clean-up never looked at the folder's work")
		}
	}
	if !folders.claim("job_1") {
		t.Fatal("job_1 could not be claimed")
	}
	defer folders.release("job_1")
	writeFileIn(t, goOn, "")

	if err := <-finished; err != nil {
		t.Fatalf("CleanupOrphanedJobFolders: %v", err)
	}
	if !pathExists(folder) {
		t.Error("the clean-up removed the folder of a job that started while it looked")
	}
}
