package usecases

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nairid/clients"
	"nairid/models"
)

// newPoolOnDisk gives a pool whose disk is as full as usedPercent says, its folder for spare folders and its main repo.
func newPoolOnDisk(t *testing.T, targetSize int, usedPercent func() (int, error)) (*WorktreePool, string, string) {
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
	return pool, worktreeBase, mainRepo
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
			pool, worktreeBase, _ := newPoolOnDisk(t, 2, diskAt(tc.usedPercent))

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
	pool, worktreeBase, _ := newPoolOnDisk(t, 3, func() (int, error) {
		checks++
		// The first check comes before the main repo is reset, the second before the first spare folder.
		if checks <= 2 {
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
	pool, _, _ := newPoolOnDisk(t, 2, func() (int, error) { return 0, errors.New("statfs: not supported") })

	pool.fillToTarget(context.Background())

	if size := pool.GetPoolSize(); size != 2 {
		t.Errorf("the pool has %d spare folders, want 2", size)
	}
}

func TestFillToTarget_AnAlmostFullDiskDeletesNothing(t *testing.T) {
	usedPercent := 50
	pool, worktreeBase, _ := newPoolOnDisk(t, 2, func() (int, error) { return usedPercent, nil })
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
	pool, _, _ := newPoolOnDisk(t, 3, diskAt(97))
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

func leaveAnUntrackedFileIn(t *testing.T, mainRepo string) string {
	t.Helper()
	untracked := filepath.Join(mainRepo, "notes.txt")
	if err := os.WriteFile(untracked, []byte("left by a job\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return untracked
}

// The main repo is cleaned before it is reset and fetched, so a file that stays proves neither ran.
func checkTheMainRepoWasLeftAlone(t *testing.T, mainRepo, untracked string) {
	t.Helper()
	if _, err := os.Stat(untracked); err != nil {
		t.Errorf("the main repo was cleaned: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mainRepo, ".git", "FETCH_HEAD")); !os.IsNotExist(err) {
		t.Errorf("the main repo fetched origin: %v", err)
	}
}

func TestFillToTarget_AnAlmostFullDiskLeavesTheMainRepoAlone(t *testing.T) {
	pool, _, mainRepo := newPoolOnDisk(t, 2, diskAt(97))
	untracked := leaveAnUntrackedFileIn(t, mainRepo)

	pool.fillToTarget(context.Background())

	checkTheMainRepoWasLeftAlone(t, mainRepo, untracked)
}

func TestAnEmptyPoolFillsAgainOnceTheDiskHasRoom(t *testing.T) {
	var usedPercent atomic.Int32
	usedPercent.Store(97)
	pool, _, _ := newPoolOnDisk(t, 2, func() (int, error) { return int(usedPercent.Load()), nil })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool.Start(ctx)
	defer pool.Stop()
	waitForInitialFill(t, pool)
	if size := pool.GetPoolSize(); size != 0 {
		t.Fatalf("the pool has %d spare folders on a 97%% full disk, want 0", size)
	}

	usedPercent.Store(50)
	if _, err := pool.Acquire("job_a", "nairid/job-a"); !errors.Is(err, ErrPoolEmpty) {
		t.Fatalf("Acquire = %v, want ErrPoolEmpty", err)
	}

	waitForPoolSize(t, pool, 2)
}

// While the disk stays full, each job start costs one look at the disk and nothing more: no reset, no
// fetch, and no loop that keeps asking.
func TestAnAlmostFullDiskCostsEachJobStartOneDiskCheck(t *testing.T) {
	var checks atomic.Int32
	pool, _, mainRepo := newPoolOnDisk(t, 2, func() (int, error) {
		checks.Add(1)
		return 97, nil
	})
	pool.staleRefreshInterval = 10 * time.Millisecond
	untracked := leaveAnUntrackedFileIn(t, mainRepo)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool.Start(ctx)
	defer pool.Stop()
	waitForInitialFill(t, pool)

	const jobStarts = 5
	for i := 1; i <= jobStarts; i++ {
		_, err := pool.Acquire(fmt.Sprintf("job_%d", i), fmt.Sprintf("nairid/job-%d", i))
		if !errors.Is(err, ErrPoolEmpty) {
			t.Fatalf("Acquire = %v, want ErrPoolEmpty", err)
		}
		want := int32(1 + i)
		for deadline := time.Now().Add(5 * time.Second); checks.Load() < want; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("after %d job starts the pool checked the disk %d times, want %d", i, checks.Load(), want)
			}
		}
	}
	time.Sleep(20 * pool.staleRefreshInterval)

	if got := checks.Load(); got != 1+jobStarts {
		t.Errorf("the pool checked the disk %d times for its start and %d job starts, want %d",
			got, jobStarts, 1+jobStarts)
	}
	if size := pool.GetPoolSize(); size != 0 {
		t.Errorf("the pool has %d spare folders on a 97%% full disk, want 0", size)
	}
	checkTheMainRepoWasLeftAlone(t, mainRepo, untracked)
}

// Only a disk that held the fill back makes a job start signal an empty pool; any other empty pool stays as before.
func TestAcquire_AnEmptyPoolTheDiskDidNotHoldBackSendsNoSignal(t *testing.T) {
	pool, _, _ := newPoolOnDisk(t, 2, diskAt(50))

	if _, err := pool.Acquire("job_a", "nairid/job-a"); !errors.Is(err, ErrPoolEmpty) {
		t.Fatalf("Acquire = %v, want ErrPoolEmpty", err)
	}

	if signals := len(pool.replenishChan); signals != 0 {
		t.Errorf("an empty pool the disk did not hold back sent %d fill signals, want 0", signals)
	}
}
