package usecases

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nairid/clients"
	"nairid/models"
)

// newPoolOnDisk gives a pool whose disk is as full as usedPercent says.
func newPoolOnDisk(t *testing.T, targetSize int, usedPercent func() (int, error)) (*WorktreePool, string) {
	t.Helper()
	mainRepo, worktreeBase, cleanup := setupTestGitRepoWithRemote(t)
	t.Cleanup(cleanup)
	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return mainRepo })
	pool := NewWorktreePool(gitClient, worktreeBase, targetSize)
	pool.diskUsedPercent = func(path string) (int, error) {
		if path != worktreeBase {
			t.Errorf("the disk check asked about %s, want the folder the spare folders go to, %s", path, worktreeBase)
		}
		return usedPercent()
	}
	return pool, worktreeBase
}

func diskAt(percent int) func() (int, error) {
	return func() (int, error) { return percent, nil }
}

func spareFoldersIn(t *testing.T, base string) []string {
	t.Helper()
	entries, err := os.ReadDir(base)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var spare []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "pool-") {
			spare = append(spare, entry.Name())
		}
	}
	return spare
}

func TestFillToTarget_MakesNoSpareFolderFrom95PercentFull(t *testing.T) {
	for _, tc := range []struct {
		usedPercent int
		want        int
	}{
		{usedPercent: 94, want: 2},
		{usedPercent: 95, want: 0},
		{usedPercent: 100, want: 0},
	} {
		t.Run(fmt.Sprintf("%d percent full", tc.usedPercent), func(t *testing.T) {
			pool, worktreeBase := newPoolOnDisk(t, 2, diskAt(tc.usedPercent))

			pool.fillToTarget(context.Background())

			if size := pool.GetPoolSize(); size != tc.want {
				t.Errorf("at %d%% full the pool has %d spare folders, want %d", tc.usedPercent, size, tc.want)
			}
			if spare := spareFoldersIn(t, worktreeBase); len(spare) != tc.want {
				t.Errorf("at %d%% full the disk holds spare folders %v, want %d", tc.usedPercent, spare, tc.want)
			}
		})
	}
}

func TestFillToTarget_StopsWhenTheDiskFillsUpDuringTheFill(t *testing.T) {
	checks := 0
	pool, worktreeBase := newPoolOnDisk(t, 3, func() (int, error) {
		checks++
		if checks == 1 {
			return 90, nil
		}
		return 96, nil
	})

	pool.fillToTarget(context.Background())

	if size := pool.GetPoolSize(); size != 1 {
		t.Errorf("the pool has %d spare folders, want the 1 made before the disk filled up", size)
	}
	if spare := spareFoldersIn(t, worktreeBase); len(spare) != 1 {
		t.Errorf("the disk holds spare folders %v, want 1", spare)
	}
}

func TestFillToTarget_ADiskCheckThatFailsHoldsNothingBack(t *testing.T) {
	pool, _ := newPoolOnDisk(t, 2, func() (int, error) { return 0, errors.New("statfs: not supported") })

	pool.fillToTarget(context.Background())

	if size := pool.GetPoolSize(); size != 2 {
		t.Errorf("the pool has %d spare folders, want 2", size)
	}
}

func TestFillToTarget_AnAlmostFullDiskDeletesNothing(t *testing.T) {
	usedPercent := 50
	pool, worktreeBase := newPoolOnDisk(t, 2, func() (int, error) { return usedPercent, nil })
	pool.fillToTarget(context.Background())
	jobPath, err := pool.Acquire("job_a", "nairid/job-a")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	kept := pool.ready[0].Path

	usedPercent = 99
	pool.fillToTarget(context.Background())

	if size := pool.GetPoolSize(); size != 1 {
		t.Errorf("the pool has %d spare folders, want the 1 it had", size)
	}
	for _, folder := range []string{kept, jobPath} {
		if _, err := os.Stat(filepath.Join(folder, "README.md")); err != nil {
			t.Errorf("%s lost its files: %v", folder, err)
		}
	}
	if spare := spareFoldersIn(t, worktreeBase); len(spare) != 1 {
		t.Errorf("the disk holds spare folders %v, want 1", spare)
	}
}

func TestWaitForInitialFill_ReleasedOnAnAlmostFullDisk(t *testing.T) {
	pool, _ := newPoolOnDisk(t, 3, diskAt(97))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool.Start(ctx)
	defer pool.Stop()

	waitForInitialFill(t, pool)

	if size := pool.GetPoolSize(); size != 0 {
		t.Errorf("the pool has %d spare folders on a 97%% full disk, want 0", size)
	}
}

// With several jobs at a time, a job of an agent with one repo still starts on a full disk: it makes
// its own folder, as it does whenever the pool is empty.
func TestAJobStillStartsOnAnAlmostFullDisk(t *testing.T) {
	mainRepo, tempHome, cleanup := setupTestGitRepoWithRemote(t)
	defer cleanup()
	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return mainRepo })
	appState := models.NewAppState("test-agent", filepath.Join(tempHome, "state.json"))
	appState.SetRepositoryContext(&models.RepositoryContext{RepoPath: mainRepo, IsRepoMode: true})
	gitUseCase := NewGitUseCase(gitClient, nil, appState)
	t.Setenv("AGENT_EXEC_USER", "")
	t.Setenv("HOME", tempHome)
	worktreeBase, err := gitUseCase.GetWorktreeBasePath()
	if err != nil {
		t.Fatal(err)
	}
	pool := NewWorktreePool(gitClient, worktreeBase, 2)
	pool.diskUsedPercent = func(string) (int, error) { return 99, nil }
	gitUseCase.SetWorktreePool(pool)
	pool.fillToTarget(context.Background())

	branchName, worktreePath, err := gitUseCase.PrepareForNewConversationWithWorktree("job_a", "fix the login test")

	if err != nil {
		t.Fatalf("the job did not start: %v", err)
	}
	if want := filepath.Join(worktreeBase, "job_a"); worktreePath != want || !gitClient.WorktreeExists(worktreePath) {
		t.Errorf("the job got folder %q, want its own worktree at %s", worktreePath, want)
	}
	if branch := gitOutput(t, worktreePath, "branch", "--show-current"); branch != branchName {
		t.Errorf("the job's folder is on %q, want %q", branch, branchName)
	}
}
