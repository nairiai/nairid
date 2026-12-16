package usecases

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nairid/clients"
	"nairid/models"
)

// gitSpyScript logs every git invocation and, while the gate file exists, holds every
// pool worktree creation after the first one. It then execs the real git binary.
const gitSpyScript = `#!/bin/sh
printf '%s\n' "$*" >> "$GIT_SPY_LOG"
case "$*" in
"worktree add "*pool-ready*)
	if [ "$(grep -c '^worktree add .*pool-ready' "$GIT_SPY_LOG")" -gt 1 ]; then
		while [ -e "$GIT_SPY_GATE" ]; do sleep 0.05; done
	fi
	;;
esac
exec "$GIT_SPY_REAL" "$@"
`

type gitSpy struct {
	logPath  string
	gatePath string
}

// installGitSpy puts a logging git wrapper first on PATH for the rest of the test.
// If gated, pool worktree creations after the first block until openGate is called.
func installGitSpy(t *testing.T, gated bool) *gitSpy {
	t.Helper()

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not found: %v", err)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(gitSpyScript), 0755); err != nil {
		t.Fatalf("Failed to write git spy: %v", err)
	}

	spy := &gitSpy{logPath: filepath.Join(dir, "calls.log"), gatePath: filepath.Join(dir, "gate")}
	if gated {
		if err := os.WriteFile(spy.gatePath, nil, 0644); err != nil {
			t.Fatalf("Failed to create gate: %v", err)
		}
		t.Cleanup(spy.openGate)
	}

	t.Setenv("GIT_SPY_LOG", spy.logPath)
	t.Setenv("GIT_SPY_GATE", spy.gatePath)
	t.Setenv("GIT_SPY_REAL", realGit)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return spy
}

func (s *gitSpy) openGate() {
	_ = os.Remove(s.gatePath)
}

// count returns how many logged git invocations start with prefix.
func (s *gitSpy) count(t *testing.T, prefix string) int {
	t.Helper()
	data, err := os.ReadFile(s.logPath)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("Failed to read git spy log: %v", err)
	}
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\nOutput: %s", args, err, string(output))
	}
	return strings.TrimSpace(string(output))
}

func waitForPoolSize(t *testing.T, pool *WorktreePool, size int) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for pool.GetPoolSize() < size {
		if time.Now().After(deadline) {
			t.Fatalf("Pool only filled to %d, expected %d", pool.GetPoolSize(), size)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func waitForInitialFill(t *testing.T, pool *WorktreePool) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		pool.WaitForInitialFill()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("WaitForInitialFill did not return")
	}
}

func TestFillToTarget_FetchesAndResolvesDefaultBranchOncePerCycle(t *testing.T) {
	mainRepo, worktreeBase, cleanup := setupTestGitRepoWithRemote(t)
	defer cleanup()

	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return mainRepo })
	pool := NewWorktreePool(gitClient, worktreeBase, 3)

	spy := installGitSpy(t, false)
	pool.fillToTarget(context.Background())

	if pool.GetPoolSize() != 3 {
		t.Fatalf("Expected 3 pool worktrees, got %d", pool.GetPoolSize())
	}
	if n := spy.count(t, "fetch "); n != 1 {
		t.Errorf("Expected 1 fetch for the whole fill, got %d", n)
	}
	if n := spy.count(t, "remote show origin"); n != 1 {
		t.Errorf("Expected 1 default branch lookup for the whole fill, got %d", n)
	}
	if n := spy.count(t, "reset --hard"); n != 1 {
		t.Errorf("Expected 1 main repo reset for the whole fill, got %d", n)
	}
	if n := spy.count(t, "worktree add "); n != 3 {
		t.Errorf("Expected 3 worktree creations, got %d", n)
	}

	// Every worktree is based on the freshly fetched origin/main
	originCommit := gitOutput(t, mainRepo, "rev-parse", "origin/main")
	for _, wt := range pool.ready {
		if wt.BaseCommit != originCommit {
			t.Errorf("Worktree %s recorded base %s, expected %s", wt.Path, wt.BaseCommit, originCommit)
		}
		if head := gitOutput(t, wt.Path, "rev-parse", "HEAD"); head != originCommit {
			t.Errorf("Worktree %s is at %s, expected %s", wt.Path, head, originCommit)
		}
	}

	// A full pool does not touch the main repo or the remote at all
	pool.fillToTarget(context.Background())
	if n := spy.count(t, "fetch "); n != 1 {
		t.Errorf("Expected no extra fetch when the pool is full, got %d fetches", n)
	}
}

func TestWaitForInitialFill_ReleasedAfterFirstWorktree(t *testing.T) {
	mainRepo, worktreeBase, cleanup := setupTestGitRepoWithRemote(t)
	defer cleanup()

	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return mainRepo })
	pool := NewWorktreePool(gitClient, worktreeBase, 3)

	spy := installGitSpy(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool.Start(ctx)
	defer pool.Stop()
	defer spy.openGate() // a gated git call would otherwise block Stop on failure

	// The second pool worktree is held by the gate, so startup must be released with one ready
	waitForInitialFill(t, pool)
	if size := pool.GetPoolSize(); size != 1 {
		t.Fatalf("Expected 1 ready worktree when the initial fill is released, got %d", size)
	}

	spy.openGate()
	waitForPoolSize(t, pool, 3)
}

func TestWaitForInitialFill_ReleasedWhenFillFails(t *testing.T) {
	notARepo := t.TempDir()

	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return notARepo })
	pool := NewWorktreePool(gitClient, filepath.Join(notARepo, "worktrees"), 3)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool.Start(ctx)
	defer pool.Stop()

	waitForInitialFill(t, pool)
	if size := pool.GetPoolSize(); size != 0 {
		t.Errorf("Expected an empty pool after a failed fill, got %d", size)
	}
}

// Jobs arriving while the rest of the pool fills in the background must not block, must not
// race the pool on the main repo, and must not have the main repo reset underneath them.
func TestJobsArrivingDuringFill(t *testing.T) {
	mainRepo, tempHome, cleanup := setupTestGitRepoWithRemote(t)
	defer cleanup()

	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return mainRepo })

	appState := models.NewAppState("test-agent", filepath.Join(tempHome, "state.json"))
	appState.SetRepositoryContext(&models.RepositoryContext{
		RepoPath:   mainRepo,
		IsRepoMode: true,
	})
	gitUseCase := NewGitUseCase(gitClient, appState)
	t.Setenv("AGENT_EXEC_USER", "")
	t.Setenv("HOME", tempHome)
	worktreeBase, err := gitUseCase.GetWorktreeBasePath()
	if err != nil {
		t.Fatalf("Failed to get worktree base path: %v", err)
	}

	pool := NewWorktreePool(gitClient, worktreeBase, 3)
	gitUseCase.SetWorktreePool(pool)

	legacyBranch := "nairid/legacy-job"
	gitOutput(t, mainRepo, "branch", legacyBranch)

	spy := installGitSpy(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool.Start(ctx)
	stopPool := sync.OnceFunc(pool.Stop)
	defer stopPool()
	defer spy.openGate() // a gated git call would otherwise block Stop on failure
	waitForInitialFill(t, pool)

	// First job takes the ready worktree
	_, pathA, err := gitUseCase.PrepareForNewConversationWithWorktree("job_a", "first")
	if err != nil {
		t.Fatalf("Job A failed: %v", err)
	}
	if pathA != filepath.Join(worktreeBase, "job_a") {
		t.Errorf("Expected job A to get a pool worktree at %s, got %s", filepath.Join(worktreeBase, "job_a"), pathA)
	}

	// Second job finds the pool empty and falls back to synchronous creation without waiting
	_, pathB, err := gitUseCase.PrepareForNewConversationWithWorktree("job_b", "second")
	if err != nil {
		t.Fatalf("Job B failed: %v", err)
	}
	if !gitClient.WorktreeExists(pathB) {
		t.Errorf("Expected job B worktree at %s", pathB)
	}

	// A recovered branch-mode job switches the main repo to its branch and starts working
	if err := gitUseCase.SwitchToJobBranch(legacyBranch); err != nil {
		t.Fatalf("SwitchToJobBranch failed: %v", err)
	}
	workFile := filepath.Join(mainRepo, "in-progress.txt")
	if err := os.WriteFile(workFile, []byte("job work"), 0644); err != nil {
		t.Fatalf("Failed to write job work: %v", err)
	}
	resetsBefore := spy.count(t, "reset --hard origin/")

	// Let the background fill finish, including the slot job A took
	spy.openGate()
	waitForPoolSize(t, pool, 3)
	stopPool()

	if n := spy.count(t, "reset --hard origin/"); n != resetsBefore {
		t.Errorf("Background fill reset the main repo %d time(s) after startup was released", n-resetsBefore)
	}
	if branch := gitOutput(t, mainRepo, "branch", "--show-current"); branch != legacyBranch {
		t.Errorf("Expected main repo to stay on %s, got %s", legacyBranch, branch)
	}
	if _, err := os.Stat(workFile); err != nil {
		t.Errorf("Job's untracked work was removed from the main repo: %v", err)
	}
	for _, wt := range pool.ready {
		if !gitClient.WorktreeExists(wt.Path) {
			t.Errorf("Pool worktree %s is not a valid worktree", wt.Path)
		}
	}
}

// Hold pool branch creation while it owns branchMu so concurrent callers must wait.
const branchCreateGateScript = `#!/bin/sh
printf '%s\n' "$*" >> "$GIT_SPY_LOG"
case "$*" in
"branch "*pool-ready*)
	while [ -e "$GIT_SPY_GATE" ]; do sleep 0.05; done
	;;
esac
exec "$GIT_SPY_REAL" "$@"
`

func installBranchCreateGate(t *testing.T) *gitSpy {
	t.Helper()

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not found: %v", err)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(branchCreateGateScript), 0755); err != nil {
		t.Fatalf("Failed to write git spy: %v", err)
	}

	spy := &gitSpy{logPath: filepath.Join(dir, "calls.log"), gatePath: filepath.Join(dir, "gate")}
	if err := os.WriteFile(spy.gatePath, nil, 0644); err != nil {
		t.Fatalf("Failed to create gate: %v", err)
	}
	t.Cleanup(spy.openGate)

	t.Setenv("GIT_SPY_LOG", spy.logPath)
	t.Setenv("GIT_SPY_GATE", spy.gatePath)
	t.Setenv("GIT_SPY_REAL", realGit)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return spy
}

// Fallback jobs and stale-branch cleanup must wait for the pool's branch mutation lock.
func TestFallbackAndCleanupDuringPoolFill_NoLockErrors(t *testing.T) {
	mainRepo, tempHome, cleanup := setupTestGitRepoWithRemote(t)
	defer cleanup()

	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return mainRepo })

	appState := models.NewAppState("test-agent", filepath.Join(tempHome, "state.json"))
	appState.SetRepositoryContext(&models.RepositoryContext{
		RepoPath:   mainRepo,
		IsRepoMode: true,
	})
	gitUseCase := NewGitUseCase(gitClient, appState)
	t.Setenv("AGENT_EXEC_USER", "")
	t.Setenv("HOME", tempHome)
	worktreeBase, err := gitUseCase.GetWorktreeBasePath()
	if err != nil {
		t.Fatalf("Failed to get worktree base path: %v", err)
	}

	pool := NewWorktreePool(gitClient, worktreeBase, 1)
	gitUseCase.SetWorktreePool(pool)

	// A stale nairid/ branch, untracked and not a pool branch, for CleanupStaleBranches
	// to pick up concurrently with the fill and the fallback.
	staleBranch := "nairid/stale-leftover"
	gitOutput(t, mainRepo, "branch", staleBranch)

	spy := installBranchCreateGate(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool.Start(ctx)
	stopPool := sync.OnceFunc(pool.Stop)
	defer stopPool()
	defer spy.openGate() // a gated git call would otherwise block Stop on failure

	// Give the fill a moment to reach the gate, holding branchMu, before the fallback
	// and cleanup try to take it too.
	deadline := time.Now().Add(5 * time.Second)
	for spy.count(t, "branch --no-track nairid/pool-ready") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("Fill never reached the gated branch-create call")
		}
		time.Sleep(10 * time.Millisecond)
	}

	jobIDs := []string{"job_a", "job_b", "job_c"}
	jobPaths := make([]string, len(jobIDs))
	var wg sync.WaitGroup
	errs := make(chan error, len(jobIDs)+1)

	for i, jobID := range jobIDs {
		wg.Add(1)
		go func(i int, jobID string) {
			defer wg.Done()
			_, path, err := gitUseCase.PrepareForNewConversationWithWorktree(jobID, "hello")
			if err != nil {
				errs <- fmt.Errorf("job %s: %w", jobID, err)
				return
			}
			jobPaths[i] = path
		}(i, jobID)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := gitUseCase.CleanupStaleBranches(); err != nil {
			errs <- fmt.Errorf("cleanup: %w", err)
		}
	}()

	// The gated branch creation must block fallback worktrees and stale-branch deletion.
	time.Sleep(300 * time.Millisecond)
	for _, jobID := range jobIDs {
		if gitClient.WorktreeExists(filepath.Join(worktreeBase, jobID)) {
			t.Errorf("Job %s's worktree exists before the gated fill released branchMu — it did not wait for the lock", jobID)
		}
	}
	if branches := gitOutput(t, mainRepo, "branch", "--list", staleBranch); branches == "" {
		t.Errorf("Stale branch %s was deleted before the gated fill released branchMu — cleanup did not wait for the lock", staleBranch)
	}

	spy.openGate()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	for i, jobID := range jobIDs {
		if jobPaths[i] == "" {
			continue // already reported above via errs
		}
		if !gitClient.WorktreeExists(jobPaths[i]) {
			t.Errorf("Job %s: worktree %s was not created", jobID, jobPaths[i])
		}
	}
	if branches := gitOutput(t, mainRepo, "branch", "--list", staleBranch); branches != "" {
		t.Errorf("Expected stale branch %s to be deleted, still present: %q", staleBranch, branches)
	}
}

// Regression: Acquire used to fetch origin and check staleness inline, putting a network
// round trip on every job's hot path. That moved to the background replenisher's periodic
// refreshStaleWorktrees — Acquire itself must not touch the network at all.
func TestAcquire_DoesNotFetchOrigin(t *testing.T) {
	mainRepo, worktreeBase, cleanup := setupTestGitRepoWithRemote(t)
	defer cleanup()

	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return mainRepo })

	pool := NewWorktreePool(gitClient, worktreeBase, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool.Start(ctx)
	waitForPoolSize(t, pool, 1)
	pool.Stop()

	// Only start the spy now, so the fill's own fetches above don't count.
	spy := installGitSpy(t, false)

	if _, err := pool.Acquire("job-no-fetch", "nairid/no-fetch"); err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}

	if n := spy.count(t, "fetch "); n != 0 {
		t.Errorf("Expected Acquire to do no fetch, got %d fetch call(s)", n)
	}
}

// refreshStaleWorktrees (the background replenisher's periodic check, not the job's hot
// path) is what's actually responsible for catching up a pool worktree whose BaseCommit
// has fallen behind origin.
func TestRefreshStaleWorktrees_UpdatesStaleEntries(t *testing.T) {
	mainRepo, worktreeBase, cleanup := setupTestGitRepoWithRemote(t)
	defer cleanup()

	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return mainRepo })

	pool := NewWorktreePool(gitClient, worktreeBase, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool.Start(ctx)
	waitForPoolSize(t, pool, 1)
	pool.Stop()

	staleCommit := pool.ready[0].BaseCommit

	newCommit := pushNewCommit(t, mainRepo)

	pool.refreshStaleWorktrees(false)

	if pool.ready[0].BaseCommit == staleCommit {
		t.Error("Expected refreshStaleWorktrees to update the stale BaseCommit")
	}
	if pool.ready[0].BaseCommit != newCommit {
		t.Errorf("Expected refreshed BaseCommit %s to match origin %s", pool.ready[0].BaseCommit, newCommit)
	}
	if head := gitOutput(t, pool.ready[0].Path, "rev-parse", "HEAD"); head != newCommit {
		t.Errorf("Expected worktree HEAD to be reset to the new commit %s, got %s", newCommit, head)
	}
}

// Active fills must fetch origin even when no entries remain.
func TestRefreshStaleWorktrees_MustFetchUpdatesOriginEvenWhenPoolIsDrainedEmpty(t *testing.T) {
	mainRepo, worktreeBase, cleanup := setupTestGitRepoWithRemote(t)
	defer cleanup()

	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return mainRepo })

	drainToEmpty := func() *WorktreePool {
		pool := NewWorktreePool(gitClient, worktreeBase, 1)
		pool.fillToTarget(context.Background())
		waitForPoolSize(t, pool, 1)
		id := fmt.Sprintf("job-drain-%d", time.Now().UnixNano())
		if _, err := pool.Acquire(id, "nairid/"+id); err != nil {
			t.Fatalf("Acquire failed: %v", err)
		}
		if pool.GetPoolSize() != 0 {
			t.Fatalf("Expected an empty pool after draining, got %d", pool.GetPoolSize())
		}
		return pool
	}

	// Both pools' own fillToTarget already fetched once while draining; push only after
	// both are set up, so each refreshStaleWorktrees call below sees a stale local ref.
	idlePool := drainToEmpty()
	fillPool := drainToEmpty()
	newCommit := pushNewCommit(t, mainRepo)

	spy := installGitSpy(t, false)
	idlePool.refreshStaleWorktrees(false)
	if n := spy.count(t, "fetch "); n != 0 {
		t.Errorf("Expected the idle ticker path (mustFetch=false) to skip the fetch on an empty pool, got %d fetch(es)", n)
	}
	if origin := gitOutput(t, mainRepo, "rev-parse", "origin/main"); origin == newCommit {
		t.Fatal("test setup error: local origin ref is already fresh before the mustFetch=true call")
	}

	fillPool.refreshStaleWorktrees(true)
	if origin := gitOutput(t, mainRepo, "rev-parse", "origin/main"); origin != newCommit {
		t.Errorf("Expected mustFetch=true to update the local origin ref to %s even on an empty pool, got %s", newCommit, origin)
	}
}

// slowWorktreeAddScript logs every git invocation and sleeps briefly on every pool
// worktree creation, so a fill spans several staleRefreshInterval windows without ever
// blocking indefinitely the way installGitSpy's gate does.
const slowWorktreeAddScript = `#!/bin/sh
printf '%s\n' "$*" >> "$GIT_SPY_LOG"
case "$*" in
"worktree add "*pool-ready*)
	sleep "$GIT_SPY_DELAY"
	;;
esac
exec "$GIT_SPY_REAL" "$@"
`

func installSlowWorktreeAddSpy(t *testing.T, delay time.Duration) *gitSpy {
	t.Helper()

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not found: %v", err)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(slowWorktreeAddScript), 0755); err != nil {
		t.Fatalf("Failed to write git spy: %v", err)
	}

	spy := &gitSpy{logPath: filepath.Join(dir, "calls.log")}
	t.Setenv("GIT_SPY_LOG", spy.logPath)
	t.Setenv("GIT_SPY_DELAY", fmt.Sprintf("%.3f", delay.Seconds()))
	t.Setenv("GIT_SPY_REAL", realGit)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return spy
}

// pushNewCommit clones mainRepo's actual remote (mainRepo itself refuses a push to its
// checked-out branch), commits a new file, and pushes it, returning the new commit hash.
func pushNewCommit(t *testing.T, mainRepo string) string {
	t.Helper()
	remoteURL := gitOutput(t, mainRepo, "remote", "get-url", "origin")
	workDir := t.TempDir()
	gitOutput(t, workDir, "clone", remoteURL, ".")
	gitOutput(t, workDir, "config", "user.email", "test@example.com")
	gitOutput(t, workDir, "config", "user.name", "Test User")
	fileName := fmt.Sprintf("new-file-%d.txt", time.Now().UnixNano())
	if err := os.WriteFile(workDir+"/"+fileName, []byte("new commit"), 0644); err != nil {
		t.Fatalf("Failed to write new file: %v", err)
	}
	gitOutput(t, workDir, "add", fileName)
	gitOutput(t, workDir, "commit", "-m", "advance main")
	gitOutput(t, workDir, "push", "origin", "HEAD")
	return gitOutput(t, workDir, "rev-parse", "HEAD")
}

// Regression for reviewer1's starvation finding: time.After re-armed inside select on
// every loop iteration never fires if another case (the replenish signal) keeps winning
// first. A ticker must fire on its own schedule regardless of how often jobs arrive.
func TestReplenisherLoop_PeriodicRefreshSurvivesContinuousReplenishSignals(t *testing.T) {
	mainRepo, worktreeBase, cleanup := setupTestGitRepoWithRemote(t)
	defer cleanup()

	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return mainRepo })

	pool := NewWorktreePool(gitClient, worktreeBase, 2)
	pool.staleRefreshInterval = 100 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool.Start(ctx)
	defer pool.Stop()
	waitForPoolSize(t, pool, 2)

	newCommit := pushNewCommit(t, mainRepo)

	// Flood signals faster than staleRefreshInterval, far longer than the interval.
	// Check freshness while replenish signals are still arriving.
	flood, stopFlood := context.WithTimeout(context.Background(), 2*time.Second)
	defer stopFlood()
	floodDone := make(chan struct{})
	go func() {
		defer close(floodDone)
		for flood.Err() == nil {
			select {
			case pool.replenishChan <- struct{}{}:
			default:
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	defer func() { <-floodDone }()

	// Must catch up within a handful of intervals, well before the flood (2s) ends.
	deadline := time.Now().Add(5 * pool.staleRefreshInterval)
	for {
		pool.mutex.Lock()
		allFresh := len(pool.ready) > 0
		for _, wt := range pool.ready {
			if wt.BaseCommit != newCommit {
				allFresh = false
			}
		}
		pool.mutex.Unlock()
		if allFresh {
			stopFlood()
			break
		}
		if time.Now().After(deadline) {
			stopFlood()
			t.Fatal("Periodic staleness refresh never caught up despite continuous replenish signals")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// After a pause the pool lags origin by the whole pause; RefreshSoon must not wait for the next tick.
func TestRefreshSoon_RefreshesBeforeTheNextTick(t *testing.T) {
	mainRepo, worktreeBase, cleanup := setupTestGitRepoWithRemote(t)
	defer cleanup()

	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return mainRepo })

	pool := NewWorktreePool(gitClient, worktreeBase, 1)
	pool.staleRefreshInterval = time.Hour
	pool.diskUsedPercent = func(string) (int, error) { return 50, nil }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool.Start(ctx)
	defer pool.Stop()
	waitForPoolSize(t, pool, 1)

	newCommit := pushNewCommit(t, mainRepo)
	pool.RefreshSoon()

	deadline := time.Now().Add(10 * time.Second)
	for {
		pool.mutex.Lock()
		fresh := len(pool.ready) == 1 && pool.ready[0].BaseCommit == newCommit
		pool.mutex.Unlock()
		if fresh {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("RefreshSoon never refreshed the stale worktree")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Regression for reviewer1's startup finding: a fully reclaimed pool skips fillToTarget's
// fetch entirely. Reclaimed entries must refresh before WaitForInitialFill releases jobs.
func TestReplenisherLoop_RefreshesReclaimedWorktreesBeforeInitialFillReleases(t *testing.T) {
	mainRepo, worktreeBase, cleanup := setupTestGitRepoWithRemote(t)
	defer cleanup()

	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return mainRepo })

	// Simulate a prior run that left one pool-ready worktree on disk, then advance the
	// remote to simulate time passing while nairid was offline.
	seedPool := NewWorktreePool(gitClient, worktreeBase, 1)
	seedPool.fillToTarget(context.Background())
	waitForPoolSize(t, seedPool, 1)
	staleCommit := seedPool.ready[0].BaseCommit

	newCommit := pushNewCommit(t, mainRepo)

	pool := NewWorktreePool(gitClient, worktreeBase, 1)
	if err := pool.ReclaimOrphanedPoolWorktrees(); err != nil {
		t.Fatalf("ReclaimOrphanedPoolWorktrees failed: %v", err)
	}
	if pool.GetPoolSize() != 1 {
		t.Fatalf("Expected the seeded worktree to be reclaimed, pool size is %d", pool.GetPoolSize())
	}
	if pool.ready[0].BaseCommit != staleCommit {
		t.Fatalf("Expected reclaim to record the worktree's actual (stale) HEAD, got %s", pool.ready[0].BaseCommit)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool.Start(ctx)
	defer pool.Stop()
	waitForInitialFill(t, pool)

	if pool.ready[0].BaseCommit != newCommit {
		t.Errorf("Expected the reclaimed worktree to be refreshed to %s before the initial fill released, got %s", newCommit, pool.ready[0].BaseCommit)
	}
	if head := gitOutput(t, pool.ready[0].Path, "rev-parse", "HEAD"); head != newCommit {
		t.Errorf("Expected the reclaimed worktree's HEAD to be reset to %s, got %s", newCommit, head)
	}
}

// Same as above but with a partially reclaimed pool (one old entry, targetSize=2):
// fillToTarget's own markInitialFillDone (fired after it creates the one entry needed
// to reach target) must not release jobs onto the still-stale reclaimed entry.
func TestReplenisherLoop_PartiallyReclaimedPool_AcquireNeverGetsTheStaleEntry(t *testing.T) {
	mainRepo, worktreeBase, cleanup := setupTestGitRepoWithRemote(t)
	defer cleanup()

	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return mainRepo })

	seedPool := NewWorktreePool(gitClient, worktreeBase, 1)
	seedPool.fillToTarget(context.Background())
	waitForPoolSize(t, seedPool, 1)

	newCommit := pushNewCommit(t, mainRepo)

	pool := NewWorktreePool(gitClient, worktreeBase, 2)
	if err := pool.ReclaimOrphanedPoolWorktrees(); err != nil {
		t.Fatalf("ReclaimOrphanedPoolWorktrees failed: %v", err)
	}
	if pool.GetPoolSize() != 1 {
		t.Fatalf("Expected exactly the one seeded worktree to be reclaimed, pool size is %d", pool.GetPoolSize())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool.Start(ctx)
	defer pool.Stop()
	waitForInitialFill(t, pool)

	// Acquire immediately, the way a job would the instant the wait releases. Check
	// every entry fillToTarget could have handed out, not just the first.
	for i := 0; i < 2; i++ {
		jobID := fmt.Sprintf("job-partial-reclaim-%d", i)
		path, err := pool.Acquire(jobID, "nairid/"+jobID)
		if err != nil {
			t.Fatalf("Acquire %d failed: %v", i, err)
		}
		if head := gitOutput(t, path, "rev-parse", "HEAD"); head != newCommit {
			t.Errorf("Acquire %d returned a worktree at %s, expected the refreshed commit %s", i, head, newCommit)
		}
	}
}

// Regression for reviewer1's A1 finding: a long fill ran to completion with no turn for
// the periodic staleness check. Real acquisitions mid-fill must land on a commit pushed
// partway through, not whatever was current when the fill started.
func TestFillToTarget_RefreshesStaleWorktreesDuringLongFillWithRealAcquisitions(t *testing.T) {
	mainRepo, worktreeBase, cleanup := setupTestGitRepoWithRemote(t)
	defer cleanup()

	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return mainRepo })

	const targetSize = 6
	pool := NewWorktreePool(gitClient, worktreeBase, targetSize)
	pool.staleRefreshInterval = 30 * time.Millisecond

	spy := installSlowWorktreeAddSpy(t, 25*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool.Start(ctx)
	defer pool.Stop()

	// Initial fill releases after the first worktree; the other five are still being
	// created by the same fillToTarget call below, each taking 25ms.
	waitForInitialFill(t, pool)
	newCommit := pushNewCommit(t, mainRepo)

	// Acquire as fast as entries appear, the way real job traffic would, for long enough
	// to span the rest of the fill. Each Acquire keeps the pool below target, extending
	// the same fillToTarget call rather than starting a new one.
	var acquiredPaths []string
	drainDeadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(drainDeadline) {
		path, err := pool.Acquire(fmt.Sprintf("job-%d", len(acquiredPaths)), fmt.Sprintf("nairid/job-%d", len(acquiredPaths)))
		if err == nil {
			acquiredPaths = append(acquiredPaths, path)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(acquiredPaths) == 0 {
		t.Fatal("Expected at least one real acquisition during the long fill")
	}

	waitForPoolSize(t, pool, targetSize)

	if n := spy.count(t, "fetch "); n < 2 {
		t.Errorf("Expected the periodic refresh to interleave at least once during the long fill, got %d fetch(es)", n)
	}

	staleAcquisitions := 0
	for _, path := range acquiredPaths {
		if head := gitOutput(t, path, "rev-parse", "HEAD"); head != newCommit {
			staleAcquisitions++
		}
	}
	if staleAcquisitions == len(acquiredPaths) {
		t.Errorf("All %d acquisitions during the fill got the pre-push commit, expected at least one to catch up to %s", len(acquiredPaths), newCommit)
	}

	pool.mutex.Lock()
	for _, wt := range pool.ready {
		if wt.BaseCommit != newCommit {
			t.Errorf("Pool worktree %s recorded base %s, expected the mid-fill commit %s", wt.Path, wt.BaseCommit, newCommit)
		}
	}
	pool.mutex.Unlock()
}
