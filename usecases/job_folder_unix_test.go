//go:build !windows

package usecases

import (
	"os"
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
		{".eksec_jobs", func(f *jobFoldersFixture, _ string, _ []models.JobRepo) string {
			return filepath.Join(f.home, ".eksec_jobs")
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
			case <-finished:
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
	jobs := filepath.Join(f.home, ".eksec_jobs")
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
	if opened, err := openDirIn(home, ".eksec_jobs"); err == nil {
		_ = opened.Close()
		t.Error("the walk opened .eksec_jobs after it became a link")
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
		t.Error("a removal through an opened root followed a link put in place of .eksec_jobs since")
	}
}
