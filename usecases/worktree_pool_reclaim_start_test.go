package usecases

import (
	"context"
	"os"
	"testing"

	"nairid/clients"
)

// reclaimSeededPool leaves one pool worktree on disk as a last run would, moves origin on, and reclaims
// the worktree into a new pool of targetSize. It returns the pool and origin's new commit.
func reclaimSeededPool(t *testing.T, targetSize int) (*WorktreePool, string) {
	t.Helper()
	mainRepo, worktreeBase, cleanup := setupTestGitRepoWithRemote(t)
	t.Cleanup(cleanup)
	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return mainRepo })

	seedPool := NewWorktreePool(gitClient, worktreeBase, 1)
	seedPool.diskUsedPercent = roomOnDisk
	seedPool.fillToTarget(context.Background())
	waitForPoolSize(t, seedPool, 1)
	newCommit := pushNewCommit(t, mainRepo)

	pool := NewWorktreePool(gitClient, worktreeBase, targetSize)
	pool.diskUsedPercent = roomOnDisk
	if err := pool.ReclaimOrphanedPoolWorktrees(); err != nil {
		t.Fatalf("ReclaimOrphanedPoolWorktrees failed: %v", err)
	}
	if pool.GetPoolSize() != 1 {
		t.Fatalf("Expected the seeded worktree to be reclaimed, pool size is %d", pool.GetPoolSize())
	}
	return pool, newCommit
}

// roomOnDisk keeps these tests from depending on how full the machine's disk is.
func roomOnDisk(string) (int, error) { return 50, nil }

func startPool(t *testing.T, pool *WorktreePool) bool {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	reclaimedFull := pool.Start(ctx)
	t.Cleanup(pool.Stop)
	return reclaimedFull
}

// The start does not wait for a full reclaimed pool, so a job may ask at once. It still gets the
// refreshed worktree, never the one the last run left.
func TestStart_FullReclaimedPool_AcquireAtOnceGetsTheRefreshedWorktree(t *testing.T) {
	pool, newCommit := reclaimSeededPool(t, 1)

	if !startPool(t, pool) {
		t.Fatal("Start() = false for a pool its reclaimed worktrees fill, want true")
	}
	path, err := pool.Acquire("job_reclaimed", "nairid/job-reclaimed")

	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	if head := gitOutput(t, path, "rev-parse", "HEAD"); head != newCommit {
		t.Errorf("Acquire returned a worktree at %s, want the refreshed %s", head, newCommit)
	}
}

func TestStart_PartlyReclaimedPoolIsWaitedFor(t *testing.T) {
	pool, _ := reclaimSeededPool(t, 2)

	if startPool(t, pool) {
		t.Error("Start() = true for a pool one reclaimed worktree of two leaves short, want false")
	}
	waitForInitialFill(t, pool)
}

// A reclaimed worktree that fails its refresh is dropped, and the pool fills back up after it.
func TestStart_FullReclaimedPool_RefillsWhatTheRefreshDropped(t *testing.T) {
	pool, newCommit := reclaimSeededPool(t, 1)
	if err := os.RemoveAll(pool.ready[0].Path); err != nil {
		t.Fatal(err)
	}

	startPool(t, pool)

	waitForInitialFill(t, pool)
	waitForPoolSize(t, pool, 1)
	if head := gitOutput(t, pool.ready[0].Path, "rev-parse", "HEAD"); head != newCommit {
		t.Errorf("The refilled worktree is at %s, want %s", head, newCommit)
	}
}

// Stop after the initial fill changes nothing for Acquire: it still hands out what the pool holds.
func TestAcquire_AfterTheInitialFillAStoppedPoolStillHandsOut(t *testing.T) {
	pool, _ := reclaimSeededPool(t, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool.Start(ctx)
	waitForInitialFill(t, pool)
	pool.Stop()

	for i := 0; i < 20; i++ {
		if err := pool.waitForInitialFill(); err != nil {
			t.Fatalf("waitForInitialFill() = %v after the fill was done, want nil", err)
		}
	}
	if _, err := pool.Acquire("job_after_stop", "nairid/job-after-stop"); err != nil {
		t.Errorf("Acquire failed: %v", err)
	}
}
