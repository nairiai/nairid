package usecases

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"nairid/clients"
	"nairid/core/log"
	"nairid/utils"
)

// ErrPoolEmpty is returned when the pool has no available worktrees.
// This is an expected condition during initial fill or high load.
var ErrPoolEmpty = errors.New("pool is empty")

// ErrPoolStopping is returned when the pool is being shut down.
var ErrPoolStopping = errors.New("pool is stopping")

// ErrWorktreeInvalid is returned when a pooled worktree is no longer a valid git worktree.
// This can happen when containers restart and the main repo's .git/worktrees/ entries are lost.
// Callers should fall back to synchronous worktree creation.
var ErrWorktreeInvalid = errors.New("pooled worktree is no longer valid")

// defaultStaleRefreshInterval is the interval between background freshness checks.
const defaultStaleRefreshInterval = 20 * time.Second

// PooledWorktree represents a pre-created worktree ready for use
type PooledWorktree struct {
	Path       string // e.g., ~/.nairi_worktrees/pool-{uuid}
	BranchName string // e.g., nairid/pool-ready-{uuid}
	BaseCommit string // Commit hash when created (for staleness check)
	CreatedAt  time.Time
}

// WorktreePool manages a pool of pre-created worktrees for fast job assignment.
// Pre-creating worktrees eliminates the 10-30+ second delay when starting jobs
// on large repositories (1GB+), providing instant worktree assignment.
type WorktreePool struct {
	ready                []PooledWorktree
	discarded            []PooledWorktree // guarded by mutex; see discardUnmovable
	mutex                sync.Mutex
	mainRepoMu           sync.Mutex // serializes git operations on the main repository (checkout, reset, clean)
	branchMu             sync.Mutex // serializes pool branch create/rename/delete (shared .git/config and reflog temp file)
	gitClient            *clients.GitClient
	basePath             string        // ~/.nairi_worktrees/
	targetSize           int           // from WORKTREE_POOL_SIZE env
	replenishChan        chan struct{} // signals replenisher
	refreshChan          chan struct{} // asks the replenisher for a staleness check now; see RefreshSoon
	stopChan             chan struct{} // for shutdown
	wg                   sync.WaitGroup
	initialFillDone      chan struct{} // closed once the first worktree is ready or the initial fill ends
	initialFillOnce      sync.Once
	staleRefreshInterval time.Duration // overridable in tests; see defaultStaleRefreshInterval
	lastStaleRefresh     time.Time     // guarded by mutex; see refreshDue
	diskUsedPercent      func(path string) (int, error)
	diskHeldBackFill     bool // guarded by mutex; the last disk check held the fill back
	started              bool // guarded by mutex; from then on Acquire waits for the initial fill
}

// NewWorktreePool creates a new worktree pool.
// gitClient: the git client used for worktree operations
// basePath: the base directory where worktrees are stored (e.g., ~/.nairi_worktrees/)
// targetSize: the target number of worktrees to maintain in the pool
func NewWorktreePool(gitClient *clients.GitClient, basePath string, targetSize int) *WorktreePool {
	return &WorktreePool{
		ready:                make([]PooledWorktree, 0, targetSize),
		gitClient:            gitClient,
		basePath:             basePath,
		targetSize:           targetSize,
		replenishChan:        make(chan struct{}, 1), // buffered to allow non-blocking sends
		refreshChan:          make(chan struct{}, 1),
		stopChan:             make(chan struct{}),
		initialFillDone:      make(chan struct{}),
		staleRefreshInterval: defaultStaleRefreshInterval,
		lastStaleRefresh:     time.Now(),
		diskUsedPercent:      utils.DiskUsedPercent,
	}
}

// Start begins the background replenisher goroutine that maintains the pool.
// This should be called after the pool is created and before acquiring worktrees.
// The context is used to signal graceful shutdown.
//
// It reports whether the worktrees reclaimed from disk already fill the pool. Then the initial
// fill only refreshes them and never resets the main repository, so the start need not
// WaitForInitialFill: Acquire and PrepareWorktreeForJob wait for the refresh themselves.
func (p *WorktreePool) Start(ctx context.Context) bool {
	p.mutex.Lock()
	p.started = true
	reclaimedFull := len(p.ready) >= p.targetSize
	p.mutex.Unlock()
	p.wg.Add(1)
	go p.replenisherLoop(ctx, reclaimedFull)
	return reclaimedFull
}

// WaitForInitialFill blocks until the initial fill has a worktree ready (or gave up).
// The fill touches the main repository's index only in its up-front reset, so once this
// returns the rest of the fill (git worktree add) cannot race job recovery for index.lock.
func (p *WorktreePool) WaitForInitialFill() {
	<-p.initialFillDone
}

// waitForInitialFill is WaitForInitialFill for a pool that may not run: it returns at once before
// Start, and ErrPoolStopping once the pool stops.
func (p *WorktreePool) waitForInitialFill() error {
	p.mutex.Lock()
	started := p.started
	p.mutex.Unlock()
	if !started {
		return nil
	}
	// Checked alone first: once the fill is done, a stopped pool still hands out what it has, as before.
	select {
	case <-p.initialFillDone:
		return nil
	default:
	}
	select {
	case <-p.initialFillDone:
		return nil
	case <-p.stopChan:
		return ErrPoolStopping
	}
}

// markInitialFillDone unblocks WaitForInitialFill. Safe to call more than once.
func (p *WorktreePool) markInitialFillDone() {
	p.initialFillOnce.Do(func() { close(p.initialFillDone) })
}

// Stop gracefully shuts down the pool and waits for the background goroutine to finish.
// This should be called during application shutdown.
func (p *WorktreePool) Stop() {
	close(p.stopChan)
	p.wg.Wait()
}

// LockMainRepo acquires the main repository mutex.
// This must be held when performing git operations (checkout, reset, clean) on the
// main repository to prevent concurrent access from the pool replenisher and
// synchronous worktree creation racing for .git/index.lock.
func (p *WorktreePool) LockMainRepo() {
	p.mainRepoMu.Lock()
}

// UnlockMainRepo releases the main repository mutex.
func (p *WorktreePool) UnlockMainRepo() {
	p.mainRepoMu.Unlock()
}

// LockBranches acquires the branch mutex. This must be held around any `git branch`
// or `git worktree add -b` call to prevent concurrent writers from colliding on
// .git/config and the branch reflog's temp file (git does not retry a lock conflict).
func (p *WorktreePool) LockBranches() {
	p.branchMu.Lock()
}

// UnlockBranches releases the branch mutex.
func (p *WorktreePool) UnlockBranches() {
	p.branchMu.Unlock()
}

// isStopping returns true if the pool has been signaled to stop.
func (p *WorktreePool) isStopping() bool {
	select {
	case <-p.stopChan:
		return true
	default:
		return false
	}
}

// Acquire gets a worktree from the pool and prepares it for a job.
// It renames the pool worktree directory and branch to match the job.
// If the pool is empty, returns an error so the caller can fall back to sync creation.
//
// Does not fetch or check staleness itself; the background replenisher does that on
// staleRefreshInterval, so a handed-out worktree can lag origin by at most that bound.
//
// Parameters:
//   - jobID: the unique identifier for the job (used as directory name)
//   - branchName: the target branch name for the job (e.g., "nairid/adjective-noun-timestamp")
//
// Returns:
//   - worktreePath: the path to the ready-to-use worktree
//   - error: if the pool is empty or operations fail
func (p *WorktreePool) Acquire(jobID, branchName string) (string, error) {
	// A start that did not wait for the initial fill may ask before reclaimed worktrees are refreshed.
	if err := p.waitForInitialFill(); err != nil {
		return "", err
	}

	p.mutex.Lock()
	if len(p.ready) == 0 {
		diskHeldBackFill := p.diskHeldBackFill
		p.mutex.Unlock()
		// Nothing else signals an empty pool, so without this it would stay empty after the disk has room again.
		if diskHeldBackFill {
			p.signalReplenish()
		}
		return "", ErrPoolEmpty
	}

	// Pop first available worktree
	pooledWT := p.ready[0]
	p.ready = p.ready[1:]
	poolSize := len(p.ready)
	p.mutex.Unlock()

	log.Info("🏊 Acquired worktree from pool (remaining: %d)", poolSize)

	// Signal replenisher to top the pool back up (non-blocking); staleness itself is
	// handled separately, on staleRefreshInterval, not by this signal.
	p.signalReplenish()

	// Validate the worktree is still registered with git before attempting to move.
	// After container restarts, the pool directory may persist on the volume but the
	// main repo's .git/worktrees/ entries get recreated fresh, breaking the git link.
	if !p.gitClient.WorktreeExists(pooledWT.Path) {
		log.Warn("⚠️ Pool worktree %s is no longer a valid git worktree, discarding", pooledWT.Path)
		p.cleanupFailedWorktree(pooledWT.Path, pooledWT.BranchName)
		return "", ErrWorktreeInvalid
	}

	// Move worktree: pool-{uuid} -> {jobID}
	// Use git worktree move instead of os.Rename to properly update git's internal tracking
	newPath := filepath.Join(p.basePath, jobID)
	if err := p.gitClient.MoveWorktree(pooledWT.Path, newPath); err != nil {
		if errors.Is(err, clients.ErrCrossDeviceMove) {
			log.Warn("⚠️ Pool worktree %s can't be renamed on this disk, discarding the spares made before it", pooledWT.Path)
			p.discardUnmovable(pooledWT)
			return "", ErrWorktreeInvalid
		}
		// Failed to move - try to clean up and return error
		log.Error("❌ Failed to move worktree from %s to %s: %v", pooledWT.Path, newPath, err)
		// Attempt to remove the broken worktree
		p.cleanupFailedWorktree(pooledWT.Path, pooledWT.BranchName)
		return "", fmt.Errorf("failed to move worktree: %w", err)
	}

	// Rename branch: nairid/pool-ready-{uuid} -> nairid/{branchName}
	if err := p.renameBranch(newPath, pooledWT.BranchName, branchName); err != nil {
		log.Error("❌ Failed to rename branch from %s to %s: %v", pooledWT.BranchName, branchName, err)
		// Try to revert the worktree move
		if revertErr := p.gitClient.MoveWorktree(newPath, pooledWT.Path); revertErr != nil {
			log.Error("❌ Failed to revert worktree move: %v", revertErr)
		}
		return "", fmt.Errorf("failed to rename branch: %w", err)
	}

	log.Info("✅ Pool worktree ready: %s (branch: %s)", newPath, branchName)
	return newPath, nil
}

// signalReplenish wakes the replenisher without blocking; signals sent while one is pending merge into it.
func (p *WorktreePool) signalReplenish() {
	select {
	case p.replenishChan <- struct{}{}:
	default:
	}
}

// RefreshSoon has the replenisher check for stale worktrees now instead of at its next tick. After a
// pause the pool lags origin by the whole pause, not by staleRefreshInterval.
func (p *WorktreePool) RefreshSoon() {
	select {
	case p.refreshChan <- struct{}{}:
	default:
	}
}

// GetPoolSize returns the current number of ready worktrees (thread-safe).
func (p *WorktreePool) GetPoolSize() int {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	return len(p.ready)
}

// GetTargetSize returns the target pool size.
func (p *WorktreePool) GetTargetSize() int {
	return p.targetSize
}

// replenisherLoop is the background goroutine that maintains the pool.
// It fills the pool on startup, responds to acquire signals, and periodically
// refreshes stale worktrees.
func (p *WorktreePool) replenisherLoop(ctx context.Context, reclaimedFull bool) {
	defer p.wg.Done()

	// Refresh reclaimed worktrees before filling: fillToTarget can release
	// WaitForInitialFill as soon as it adds one entry, before a partially reclaimed
	// pool reaches target size, so anything already in p.ready must be fresh first.
	log.Info("🔄 Worktree pool: starting initial fill (target size: %d)", p.targetSize)
	p.refreshStaleWorktrees(false)
	// A full reclaimed pool's start does not wait here, so its main repository reset must not
	// run now; a refresh that dropped worktrees gets them back through the loop instead.
	if !reclaimedFull {
		p.fillToTarget(ctx)
	}
	p.markInitialFillDone()
	log.Info("✅ Worktree pool: initial fill complete (pool size: %d)", p.GetPoolSize())
	if reclaimedFull && p.GetPoolSize() < p.targetSize {
		p.signalReplenish()
	}

	// A ticker, not time.After, so a steady stream of replenish signals can't starve the
	// periodic refresh: time.After inside select would be re-armed on every loop
	// iteration and never fire if another case keeps winning first.
	staleTicker := time.NewTicker(p.staleRefreshInterval)
	defer staleTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Info("🛑 Worktree pool replenisher stopped (context cancelled)")
			return
		case <-p.stopChan:
			log.Info("🛑 Worktree pool replenisher stopped (stop signal)")
			return
		case <-p.replenishChan:
			log.Debug("🔄 Worktree pool: replenish signal received")
			p.deleteDiscarded(ctx)
			p.fillToTarget(ctx)
		case <-staleTicker.C:
			// Periodic staleness check; see staleRefreshInterval.
			log.Debug("🔄 Worktree pool: periodic staleness check")
			p.refreshStaleWorktrees(false)
		case <-p.refreshChan:
			log.Info("🔄 Worktree pool: checking for stale worktrees now")
			p.refreshStaleWorktrees(false)
		}
	}
}

// fillToTarget creates worktrees until the pool reaches target size.
// The main repo reset, fetch and default branch lookup run once per cycle; every
// missing worktree is then created from the same origin/<default-branch> ref.
func (p *WorktreePool) fillToTarget(ctx context.Context) {
	if p.GetPoolSize() >= p.targetSize || p.fillInterrupted(ctx) || p.diskAlmostFull() {
		return
	}

	defaultBranch, err := p.prepareFillCycle()
	if err != nil {
		log.Error("❌ Worktree pool: failed to replenish: %v", err)
		return
	}

	for p.GetPoolSize() < p.targetSize {
		// Check for cancellation before each replenish
		if p.fillInterrupted(ctx) {
			return
		}

		// A long fill (many missing worktrees, or jobs draining the pool as fast as
		// this creates them) would otherwise monopolize the replenisher goroutine and
		// starve the periodic staleness check; give it a turn between creations.
		if p.refreshDue() {
			p.refreshStaleWorktrees(true)
		}

		if p.diskAlmostFull() {
			return
		}
		if err := p.createPooledWorktree(defaultBranch); err != nil {
			log.Error("❌ Worktree pool: failed to replenish: %v", err)
			return // back off on errors
		}
		p.markInitialFillDone()
	}
}

// diskAlmostFull holds back spare folders, never a job: with the pool empty a job makes its own folder.
// A disk that cannot be read holds nothing back.
func (p *WorktreePool) diskAlmostFull() bool {
	usedPercent, err := p.diskUsedPercent(p.basePath)
	almostFull := err == nil && usedPercent >= utils.DiskAlmostFullPercent
	p.mutex.Lock()
	p.diskHeldBackFill = almostFull
	p.mutex.Unlock()
	if err != nil {
		log.Warn("⚠️ Worktree pool: filling as usual, the disk check failed: %v", err)
	} else if almostFull {
		log.Warn("⚠️ Worktree pool: the disk is %d%% full, so no spare folder is made", usedPercent)
	}
	return almostFull
}

// fillInterrupted reports whether the fill should stop due to cancellation or shutdown.
func (p *WorktreePool) fillInterrupted(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		log.Info("🛑 Worktree pool: fill interrupted by context cancellation")
		return true
	case <-p.stopChan:
		log.Info("🛑 Worktree pool: fill interrupted by stop signal")
		return true
	default:
		return false
	}
}

// prepareFillCycle resets the main repo to the freshly fetched default branch and
// returns the default branch name for the worktrees created in this cycle.
func (p *WorktreePool) prepareFillCycle() (string, error) {
	if p.isStopping() {
		return "", ErrPoolStopping
	}

	// Ensure base directory exists
	if err := clients.EnsureWorktreeBaseDir(p.basePath); err != nil {
		return "", fmt.Errorf("failed to create base directory: %w", err)
	}

	// Serialize the reset with synchronous worktree creation to avoid index.lock conflicts.
	// Finish it before releasing startup so recovery can use the main repo safely.
	p.mainRepoMu.Lock()
	defaultBranch, err := p.resetMainRepoToDefaultBranch()
	p.mainRepoMu.Unlock()
	if err != nil {
		return "", fmt.Errorf("failed to reset main repo before worktree creation: %w", err)
	}

	return defaultBranch, nil
}

// createPooledWorktree creates one worktree from origin/<defaultBranch> and adds it to the pool.
// It does not touch the main repository's index or working tree.
func (p *WorktreePool) createPooledWorktree(defaultBranch string) error {
	// Check for stop signal before starting
	if p.isStopping() {
		return ErrPoolStopping
	}

	// Generate unique ID
	id := uuid.New().String()[:8]
	wtPath := filepath.Join(p.basePath, fmt.Sprintf("pool-%s", id))
	branchName := fmt.Sprintf("nairid/pool-ready-%s", id)

	// Get current origin commit for staleness tracking (local ref lookup, no network)
	baseCommit, err := p.gitClient.GetOriginCommit(defaultBranch)
	if err != nil {
		return fmt.Errorf("failed to get origin commit: %w", err)
	}

	// Create the branch from origin/<default-branch> (what git worktree add -b does first) under
	// branchMu, like every branch write. The slow checkout runs unlocked.
	baseRef := fmt.Sprintf("origin/%s", defaultBranch)
	p.branchMu.Lock()
	err = p.gitClient.CreateBranch(branchName, baseRef)
	p.branchMu.Unlock()
	if err != nil {
		return fmt.Errorf("failed to create worktree branch: %w", err)
	}
	if err := p.gitClient.AddWorktreeForBranch(wtPath, branchName); err != nil {
		p.deleteBranch(branchName)
		return fmt.Errorf("failed to create worktree: %w", err)
	}

	// Add to pool
	pooledWT := PooledWorktree{
		Path:       wtPath,
		BranchName: branchName,
		BaseCommit: baseCommit,
		CreatedAt:  time.Now(),
	}

	p.mutex.Lock()
	p.ready = append(p.ready, pooledWT)
	poolSize := len(p.ready)
	p.mutex.Unlock()

	log.Info("✅ Worktree pool: created pool worktree (pool size: %d)", poolSize)
	return nil
}

// refreshWorktreeAfterFetch resets a worktree to the latest origin/<defaultBranch>.
// Use this when the caller has already fetched from origin.
func (p *WorktreePool) refreshWorktreeAfterFetch(wtPath, defaultBranch string) error {
	// Reset hard to origin/main
	if err := p.gitClient.ResetHardInWorktreeToRef(wtPath, fmt.Sprintf("origin/%s", defaultBranch)); err != nil {
		return fmt.Errorf("reset failed: %w", err)
	}

	return nil
}

// refreshDue reports whether staleRefreshInterval has elapsed since the last refresh,
// so a long fillToTarget can interleave refreshes instead of blocking them entirely.
func (p *WorktreePool) refreshDue() bool {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	return time.Since(p.lastStaleRefresh) >= p.staleRefreshInterval
}

// refreshStaleWorktrees resets stale entries outside the lock, returning only successful resets.
// mustFetch refreshes origin even when active jobs have drained the pool.
func (p *WorktreePool) refreshStaleWorktrees(mustFetch bool) {
	p.mutex.Lock()
	p.lastStaleRefresh = time.Now()
	empty := len(p.ready) == 0
	p.mutex.Unlock()
	if empty && !mustFetch {
		return
	}

	if err := p.gitClient.FetchOrigin(); err != nil {
		log.Warn("⚠️ Failed to fetch from origin for periodic staleness check: %v", err)
		return
	}
	if empty {
		return
	}

	defaultBranch, currentCommit, err := p.getCurrentOriginCommit()
	if err != nil {
		log.Warn("⚠️ Failed to get current origin commit for staleness check: %v", err)
		return
	}

	p.mutex.Lock()
	var stale []PooledWorktree
	fresh := make([]PooledWorktree, 0, len(p.ready))
	for _, wt := range p.ready {
		if wt.BaseCommit == currentCommit {
			fresh = append(fresh, wt)
		} else {
			stale = append(stale, wt)
		}
	}
	p.ready = fresh
	p.mutex.Unlock()

	if len(stale) == 0 {
		return
	}

	recovered := make([]PooledWorktree, 0, len(stale))
	for _, wt := range stale {
		log.Debug("🔄 Refreshing stale worktree: %s", wt.Path)
		if err := p.refreshWorktreeAfterFetch(wt.Path, defaultBranch); err != nil {
			log.Warn("⚠️ Failed to refresh worktree %s, dropping it: %v", wt.Path, err)
			p.cleanupFailedWorktree(wt.Path, wt.BranchName)
			continue
		}
		wt.BaseCommit = currentCommit
		recovered = append(recovered, wt)
	}

	if len(recovered) > 0 {
		p.mutex.Lock()
		p.ready = append(p.ready, recovered...)
		p.mutex.Unlock()
	}

	log.Info("✅ Worktree pool: refreshed %d stale worktrees, dropped %d", len(recovered), len(stale)-len(recovered))
}

// renameBranch renames a branch in a worktree. Concurrent renames clobber each other's
// logs/refs/.tmp-renamed-log and all of them rewrite .git/config, so they hold branchMu.
func (p *WorktreePool) renameBranch(wtPath, oldBranch, newBranch string) error {
	p.branchMu.Lock()
	defer p.branchMu.Unlock()
	return p.gitClient.RenameBranchInWorktree(wtPath, oldBranch, newBranch)
}

// deleteBranch deletes a pool branch, logging failures. It holds branchMu because
// git branch -D rewrites .git/config.
func (p *WorktreePool) deleteBranch(branchName string) {
	p.branchMu.Lock()
	defer p.branchMu.Unlock()
	if err := p.gitClient.DeleteLocalBranch(branchName); err != nil {
		log.Warn("⚠️ Failed to delete branch %s: %v", branchName, err)
	}
}

// unlinkPoolBranch clears the link that pool branches made before --no-track carry. No job has used
// a pool branch, so any link is cleared, without asking origin which branch is the default.
func (p *WorktreePool) unlinkPoolBranch(wtPath, branchName string) error {
	upstream, err := p.gitClient.UpstreamOfBranchInWorktree(wtPath, branchName)
	if err != nil || upstream == "" {
		return err
	}
	p.branchMu.Lock()
	defer p.branchMu.Unlock()
	_, err = p.gitClient.UnsetUpstreamIfInWorktree(wtPath, branchName, upstream)
	return err
}

// getCurrentOriginCommit returns the default branch and the commit hash of origin/<default-branch>.
func (p *WorktreePool) getCurrentOriginCommit() (string, string, error) {
	// Get default branch
	defaultBranch, err := p.gitClient.GetDefaultBranch()
	if err != nil {
		return "", "", err
	}

	commit, err := p.gitClient.GetOriginCommit(defaultBranch)
	if err != nil {
		return "", "", err
	}
	return defaultBranch, commit, nil
}

// resetMainRepoToDefaultBranch resets the main repository to the freshly fetched
// default branch and returns its name. This prevents cross-pollination of changes
// when creating new worktrees.
func (p *WorktreePool) resetMainRepoToDefaultBranch() (string, error) {
	// Clean untracked files
	if err := p.gitClient.CleanUntracked(); err != nil {
		return "", fmt.Errorf("failed to clean untracked: %w", err)
	}

	// Get default branch
	defaultBranch, err := p.gitClient.GetDefaultBranch()
	if err != nil {
		return "", fmt.Errorf("failed to get default branch: %w", err)
	}

	// Checkout default branch
	if err := p.gitClient.CheckoutBranch(defaultBranch); err != nil {
		return "", fmt.Errorf("failed to checkout default branch: %w", err)
	}

	// Fetch latest from origin and hard-reset to origin/<default-branch>.
	// This replaces the previous pull --rebase approach which could fail when local
	// and remote branches diverge (e.g. after force-pushes or failed rebases).
	if err := p.gitClient.FetchOrigin(); err != nil {
		return "", fmt.Errorf("failed to fetch from origin: %w", err)
	}

	p.gitClient.KeepCommitsNotOnOrigin(defaultBranch)
	originRef := fmt.Sprintf("origin/%s", defaultBranch)
	if err := p.gitClient.ResetHardToRef(originRef); err != nil {
		return "", fmt.Errorf("failed to reset to %s: %w", originRef, err)
	}

	return defaultBranch, nil
}

// cleanupFailedWorktree attempts to clean up a worktree that failed during acquisition.
func (p *WorktreePool) cleanupFailedWorktree(wtPath, branchName string) {
	// Try to remove the worktree via git first
	if err := p.gitClient.RemoveWorktree(wtPath); err != nil {
		log.Warn("⚠️ Failed to remove failed worktree via git %s: %v, falling back to os.RemoveAll", wtPath, err)
		// Fallback: if git worktree remove fails (e.g. worktree is no longer registered),
		// remove the directory directly. This matches the pattern used in
		// CleanupStaleJobWorktrees and ReclaimOrphanedPoolWorktrees.
		if err := os.RemoveAll(wtPath); err != nil {
			log.Warn("⚠️ Failed to remove failed worktree directory %s: %v", wtPath, err)
		}
	}

	// Try to delete the branch
	p.deleteBranch(branchName)
}

// discardUnmovable drops failed and every spare still in the pool: the same disk layer can hold them all.
// The replenisher deletes them, as the job that found out is waiting for its own worktree.
func (p *WorktreePool) discardUnmovable(failed PooledWorktree) {
	p.mutex.Lock()
	p.discarded = append(append(p.discarded, failed), p.ready...)
	p.ready = nil
	p.mutex.Unlock()
	p.signalReplenish()
}

// deleteDiscarded runs before a fill, so the new spares get the room. What a stop leaves behind is
// reclaimed on the next start.
func (p *WorktreePool) deleteDiscarded(ctx context.Context) {
	p.mutex.Lock()
	discarded := p.discarded
	p.discarded = nil
	p.mutex.Unlock()
	for _, wt := range discarded {
		if p.fillInterrupted(ctx) {
			return
		}
		p.cleanupFailedWorktree(wt.Path, wt.BranchName)
	}
}

// CleanupPool removes all pool worktrees. This should be called during shutdown
// if you want to clean up pool resources.
func (p *WorktreePool) CleanupPool() error {
	p.mutex.Lock()
	defer p.mutex.Unlock()

	log.Info("🧹 Cleaning up worktree pool (%d worktrees)", len(p.ready))

	for _, wt := range p.ready {
		// Remove worktree
		if err := p.gitClient.RemoveWorktree(wt.Path); err != nil {
			log.Warn("⚠️ Failed to remove pool worktree %s: %v", wt.Path, err)
		}

		// Delete the branch
		if err := p.gitClient.DeleteLocalBranch(wt.BranchName); err != nil {
			log.Warn("⚠️ Failed to delete pool branch %s: %v", wt.BranchName, err)
		}
	}

	p.ready = nil
	return nil
}

// CleanupStaleJobWorktrees scans the base path for job worktree directories
// (j_* legacy and job_* current naming) that have broken git references and
// removes them. This can happen when containers are recreated - the volume
// preserves old job worktrees but the main repo's .git/worktrees/ directory
// gets recreated fresh, breaking the git links.
func (p *WorktreePool) CleanupStaleJobWorktrees() error {
	return cleanupStaleJobWorktreesIn(p.basePath)
}

func cleanupStaleJobWorktreesIn(basePath string) error {
	log.Info("🔍 Scanning for stale job worktrees with broken git references")

	// Check if worktree directory exists
	if _, err := os.Stat(basePath); os.IsNotExist(err) {
		log.Info("ℹ️ Worktree base directory doesn't exist - nothing to clean up")
		return nil
	}

	// List all directories in base path
	entries, err := os.ReadDir(basePath)
	if err != nil {
		return fmt.Errorf("failed to read worktree directory: %w", err)
	}

	removedCount := 0

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		// Only process job worktree directories. Both j_* (legacy) and job_*
		// (current, post-rename) prefixes are accepted.
		name := entry.Name()
		if !strings.HasPrefix(name, "j_") && !strings.HasPrefix(name, "job_") || keptRecently(name) {
			continue
		}

		wtPath := filepath.Join(basePath, entry.Name())

		// Check if the worktree has a valid git reference
		// A broken worktree will have a .git file pointing to a non-existent directory
		gitPath := filepath.Join(wtPath, ".git")
		gitInfo, err := os.Stat(gitPath)
		if err != nil {
			// No .git at all - definitely broken
			log.Info("🗑️ Removing job worktree with missing .git: %s", wtPath)
			if err := os.RemoveAll(wtPath); err != nil {
				log.Warn("⚠️ Failed to remove broken worktree %s: %v", wtPath, err)
			} else {
				removedCount++
			}
			continue
		}

		// If .git is a file (not a directory), it's a worktree link
		// Check if the gitdir it points to exists
		if !gitInfo.IsDir() {
			gitContent, err := os.ReadFile(gitPath)
			if err != nil {
				log.Warn("⚠️ Failed to read .git file in %s: %v", wtPath, err)
				continue
			}

			// Parse "gitdir: /path/to/main/repo/.git/worktrees/xxx"
			gitdirLine := strings.TrimSpace(string(gitContent))
			if !strings.HasPrefix(gitdirLine, "gitdir: ") {
				log.Warn("⚠️ Invalid .git file format in %s", wtPath)
				continue
			}

			gitdirPath := strings.TrimPrefix(gitdirLine, "gitdir: ")
			if !filepath.IsAbs(gitdirPath) { // as git writes it with worktree.useRelativePaths
				// Not filepath.Join: it drops each ".." before links are followed, which is wrong in a linked home.
				gitdirPath = wtPath + string(filepath.Separator) + gitdirPath
			}

			// Check if the referenced gitdir exists
			if _, err := os.Stat(gitdirPath); os.IsNotExist(err) {
				log.Info("🗑️ Removing job worktree with broken git reference: %s (points to non-existent: %s)", wtPath, gitdirPath)
				if err := os.RemoveAll(wtPath); err != nil {
					log.Warn("⚠️ Failed to remove broken worktree %s: %v", wtPath, err)
				} else {
					removedCount++
				}
				continue
			}
		}

		// Worktree appears valid
		log.Debug("✅ Job worktree has valid git reference: %s", wtPath)
	}

	if removedCount > 0 {
		log.Info("✅ Stale job worktree cleanup: removed %d broken worktrees", removedCount)
	} else {
		log.Info("✅ No stale job worktrees found")
	}

	return nil
}

// ReclaimOrphanedPoolWorktrees scans the base path for pool-* directories
// that aren't tracked and either reclaims them to the pool or removes them.
// This handles crash recovery scenarios.
func (p *WorktreePool) ReclaimOrphanedPoolWorktrees() error {
	log.Info("🔍 Scanning for orphaned pool worktrees")

	// Check if worktree directory exists
	if _, err := os.Stat(p.basePath); os.IsNotExist(err) {
		log.Info("ℹ️ Worktree base directory doesn't exist - nothing to reclaim")
		return nil
	}

	// List all directories in base path
	entries, err := os.ReadDir(p.basePath)
	if err != nil {
		return fmt.Errorf("failed to read worktree directory: %w", err)
	}

	reclaimedCount := 0
	removedCount := 0

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		// Only process pool-* directories
		if !strings.HasPrefix(entry.Name(), "pool-") {
			continue
		}

		wtPath := filepath.Join(p.basePath, entry.Name())
		log.Info("🔍 Found orphaned pool worktree: %s", wtPath)

		// Check if it's a valid worktree
		if !p.gitClient.WorktreeExists(wtPath) {
			// Not a valid worktree, remove the directory
			log.Info("🗑️ Removing invalid pool directory: %s", wtPath)
			if err := os.RemoveAll(wtPath); err != nil {
				log.Warn("⚠️ Failed to remove invalid directory %s: %v", wtPath, err)
			} else {
				removedCount++
			}
			continue
		}

		// Get the branch name from the worktree
		branchName, err := p.gitClient.GetCurrentBranchInWorktree(wtPath)
		if err != nil {
			log.Warn("⚠️ Failed to get branch for worktree %s: %v", wtPath, err)
			continue
		}

		// Only reclaim if it has a pool-ready branch (nairid/ or legacy eksecd/ prefix)
		if !strings.HasPrefix(branchName, "nairid/pool-ready-") && !strings.HasPrefix(branchName, "eksecd/pool-ready-") {
			log.Info("⚠️ Worktree %s has non-pool branch %s, removing", wtPath, branchName)
			if err := p.gitClient.RemoveWorktree(wtPath); err != nil {
				log.Warn("⚠️ Failed to remove worktree: %v", err)
			} else {
				removedCount++
			}
			continue
		}

		if err := p.unlinkPoolBranch(wtPath, branchName); err != nil {
			log.Warn("⚠️ Failed to unlink reclaimed worktree %s: %v", wtPath, err)
			continue
		}

		// Reclaim to pool. BaseCommit is the worktree's own HEAD, not origin's current
		// commit: it may have sat since before an outage, and the startup
		// refreshStaleWorktrees pass needs its real base to know whether to refresh it.
		headCommit, err := p.gitClient.GetLatestCommitHashInWorktree(wtPath)
		if err != nil {
			log.Warn("⚠️ Failed to get HEAD for reclaimed worktree %s: %v", wtPath, err)
			continue
		}

		p.mutex.Lock()
		if len(p.ready) < p.targetSize {
			pooledWT := PooledWorktree{
				Path:       wtPath,
				BranchName: branchName,
				BaseCommit: headCommit,
				CreatedAt:  time.Now(),
			}
			p.ready = append(p.ready, pooledWT)
			reclaimedCount++
			log.Info("♻️ Reclaimed pool worktree: %s", wtPath)
		} else {
			// Pool is full, remove the worktree
			p.mutex.Unlock()
			log.Info("🗑️ Pool full, removing excess worktree: %s", wtPath)
			if err := p.gitClient.RemoveWorktree(wtPath); err != nil {
				log.Warn("⚠️ Failed to remove excess worktree: %v", err)
			} else {
				removedCount++
			}
			continue
		}
		p.mutex.Unlock()
	}

	if reclaimedCount > 0 || removedCount > 0 {
		log.Info("✅ Pool worktree recovery: reclaimed %d, removed %d", reclaimedCount, removedCount)
	}

	return nil
}
