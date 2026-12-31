package usecases

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lucasepe/codename"

	"nairid/clients"
	"nairid/core/log"
	"nairid/models"
)

// ErrJobReleased means the backend gave the job to another agent before its work was pushed.
var ErrJobReleased = errors.New("the job went to another agent")

type GitUseCase struct {
	gitClient    *clients.GitClient
	appState     *models.AppState
	lastGHToken  string
	worktreePool *WorktreePool
	orphanMu     sync.Mutex // held while an orphaned worktree is checked for a last time and removed
	namespace    string     // per-instance namespace for worktree isolation (sanitized agent ID or repo identifier)
}

type AutoCommitResult struct {
	PullRequestLink string
	CommitHash      string
	RepositoryURL   string
}

func NewGitUseCase(
	gitClient *clients.GitClient,
	appState *models.AppState,
) *GitUseCase {
	return &GitUseCase{
		gitClient: gitClient,
		appState:  appState,
	}
}

func (g *GitUseCase) GithubTokenUpdateHook() {
	// Check if we're in repo mode
	repoContext := g.appState.GetRepositoryContext()
	if !repoContext.IsRepoMode {
		log.Debug("No-repo mode: Skipping GitHub token update hook")
		return
	}

	// Get the GitHub token from environment
	ghToken := os.Getenv("GH_TOKEN")
	if ghToken == "" {
		log.Debug("No GH_TOKEN environment variable found, skipping remote URL update")
		return
	}

	// Only update if token has changed
	if ghToken == g.lastGHToken {
		log.Debug("GH_TOKEN unchanged, skipping remote URL update")
		return
	}

	log.Info("🔄 GH_TOKEN changed, updating Git remote URL with new token")
	if err := g.gitClient.UpdateRemoteURLWithToken(ghToken); err != nil {
		log.Error("Failed to update Git remote URL with token: %v", err)
		// Don't fail the entire reload process, just log the error
		return
	}

	// Store the new token after successful update
	g.lastGHToken = ghToken
	log.Info("✅ Successfully updated Git remote URL with refreshed token")
}

func (g *GitUseCase) ValidateGitEnvironment() error {
	log.Info("📋 Starting to validate Git environment")

	// Check if we're in a Git repository
	if err := g.gitClient.IsGitRepository(); err != nil {
		log.Error("❌ Not in a Git repository: %v", err)
		return fmt.Errorf("nairid must be run from within a Git repository: %w", err)
	}

	// Check if we're at the Git repository root
	if err := g.gitClient.IsGitRepositoryRoot(); err != nil {
		log.Error("❌ Not at Git repository root: %v", err)
		return fmt.Errorf("nairid must be run from the Git repository root: %w", err)
	}

	// Check if remote repository exists
	if err := g.gitClient.HasRemoteRepository(); err != nil {
		log.Error("❌ No remote repository configured: %v", err)
		return fmt.Errorf("git repository must have a remote configured: %w", err)
	}

	// Check if GitHub CLI is available (for PR creation)
	if err := g.gitClient.IsGitHubCLIAvailable(); err != nil {
		log.Error("❌ GitHub CLI not available: %v", err)
		return fmt.Errorf("GitHub CLI (gh) must be installed and configured: %w", err)
	}

	// Validate remote repository access credentials
	if err := g.gitClient.ValidateRemoteAccess(); err != nil {
		log.Error("❌ Remote repository access validation failed: %v", err)
		return fmt.Errorf("remote repository access validation failed: %w", err)
	}

	// Get and store repository identifier
	repoIdentifier, err := g.gitClient.GetRepositoryIdentifier()
	if err != nil {
		log.Error("❌ Failed to get repository identifier: %v", err)
		return fmt.Errorf("failed to get repository identifier: %w", err)
	}

	// Update repository context with identifier
	repoCtx := g.appState.GetRepositoryContext()
	repoCtx.RepositoryIdentifier = repoIdentifier
	g.appState.SetRepositoryContext(repoCtx)
	log.Info("📦 Repository identifier: %s", repoIdentifier)

	log.Info("✅ Git environment validation passed")
	log.Info("📋 Completed successfully - validated Git environment")
	return nil
}

// PullLatestChanges pulls latest changes on the current branch
// If the remote branch has been deleted, this returns a special error that should be handled
// by abandoning the job and switching to the default branch
func (g *GitUseCase) PullLatestChanges() error {
	log.Info("📋 Starting to pull latest changes")

	// Check if we're in repo mode
	repoContext := g.appState.GetRepositoryContext()
	if !repoContext.IsRepoMode {
		log.Info("📦 No-repo mode: Skipping pull latest changes")
		return nil
	}

	if err := g.gitClient.PullLatest(); err != nil {
		// Check if error is due to remote branch being deleted
		// This likely means the PR was merged or branch was manually removed
		// The caller should abandon the job and clean up
		if strings.Contains(err.Error(), "remote branch deleted") {
			log.Warn("⚠️ Remote branch was deleted - job should be abandoned")
			return fmt.Errorf("remote branch deleted, cannot continue job: %w", err)
		}

		log.Error("❌ Failed to pull latest changes: %v", err)
		return fmt.Errorf("failed to pull latest changes: %w", err)
	}

	log.Info("✅ Successfully pulled latest changes")
	log.Info("📋 Completed successfully - pulled latest changes")
	return nil
}

func (g *GitUseCase) SwitchToJobBranch(branchName string) error {
	log.Info("📋 Starting to switch to job branch: %s", branchName)

	// Check if we're in repo mode
	repoContext := g.appState.GetRepositoryContext()
	if !repoContext.IsRepoMode {
		log.Info("📦 No-repo mode: Skipping branch switch")
		return nil
	}

	// Step 1: Reset hard current branch to discard uncommitted changes
	if err := g.gitClient.ResetHard(); err != nil {
		log.Error("❌ Failed to reset hard: %v", err)
		return fmt.Errorf("failed to reset hard: %w", err)
	}

	// Step 2: Clean untracked files
	if err := g.gitClient.CleanUntracked(); err != nil {
		log.Error("❌ Failed to clean untracked files: %v", err)
		return fmt.Errorf("failed to clean untracked files: %w", err)
	}

	// Step 3: Get default branch and checkout to it
	defaultBranch, err := g.gitClient.GetDefaultBranch()
	if err != nil {
		log.Error("❌ Failed to get default branch: %v", err)
		return fmt.Errorf("failed to get default branch: %w", err)
	}

	if err := g.gitClient.CheckoutBranch(defaultBranch); err != nil {
		log.Error("❌ Failed to checkout default branch %s: %v", defaultBranch, err)
		return fmt.Errorf("failed to checkout default branch %s: %w", defaultBranch, err)
	}

	// Step 4: Pull latest changes (this should always succeed on default branch)
	err = g.gitClient.PullLatest()
	if errors.Is(err, clients.ErrPullConflict) {
		// Local commits on the default branch conflict with GitHub's: they are kept under nairid's
		// refs, and the local default branch becomes GitHub's, as when a new job starts.
		g.gitClient.KeepCommitsNotOnOrigin(defaultBranch)
		err = g.gitClient.ResetHardToRef("origin/" + defaultBranch)
	}
	if err != nil {
		log.Error("❌ Failed to pull latest changes: %v", err)
		return fmt.Errorf("failed to pull latest changes: %w", err)
	}

	// Step 5: Checkout target branch
	// First check if the branch exists locally
	localBranches, err := g.gitClient.GetLocalBranches()
	if err != nil {
		log.Error("❌ Failed to get local branches: %v", err)
		return fmt.Errorf("failed to get local branches: %w", err)
	}

	branchExistsLocally := false
	for _, branch := range localBranches {
		if branch == branchName {
			branchExistsLocally = true
			break
		}
	}

	// Prune stale worktree references before checkout
	// This handles cases where a worktree directory was deleted but git still has a reference
	if err := g.gitClient.PruneWorktrees(); err != nil {
		log.Warn("⚠️ Failed to prune stale worktrees: %v", err)
		// Continue anyway - this is a best-effort cleanup
	}

	if branchExistsLocally {
		// Branch exists locally, checkout normally
		if err := g.gitClient.CheckoutBranch(branchName); err != nil {
			log.Error("❌ Failed to checkout local branch %s: %v", branchName, err)
			return fmt.Errorf("failed to checkout target branch %s: %w", branchName, err)
		}
	} else {
		// Branch doesn't exist locally, check if it exists on remote
		log.Info("ℹ️ Branch %s not found locally, checking remote", branchName)

		remoteExists, err := g.gitClient.RemoteBranchExists(branchName)
		if err != nil {
			log.Error("❌ Failed to check if remote branch exists %s: %v", branchName, err)
			return fmt.Errorf("failed to check if remote branch exists %s: %w", branchName, err)
		}

		if !remoteExists {
			log.Error("❌ Branch %s not found locally or on remote", branchName)
			return fmt.Errorf("branch %s not found locally or on remote", branchName)
		}

		// Branch exists on remote, fetch and checkout
		log.Info("✅ Branch %s found on remote, fetching and checking out", branchName)
		if err := g.gitClient.CheckoutRemoteBranch(branchName); err != nil {
			log.Error("❌ Failed to checkout remote branch %s: %v", branchName, err)
			return fmt.Errorf("failed to checkout target branch %s: %w", branchName, err)
		}
	}

	log.Info("✅ Successfully switched to job branch: %s", branchName)
	log.Info("📋 Completed successfully - switched to job branch")
	return nil
}

const heldWorkStashMessage = "nairid: uncommitted changes kept while the state file was unreadable"

func (g *GitUseCase) PrepareForNewConversation(conversationHint string) (string, error) {
	log.Info("📋 Starting to prepare for new conversation")

	// Check if we're in repo mode
	repoContext := g.appState.GetRepositoryContext()
	if !repoContext.IsRepoMode {
		log.Info("📦 No-repo mode: Skipping branch creation")
		return "", nil // Return empty branch name in no-repo mode
	}
	g.InstallPushGuard()

	// Generate random branch name
	branchName, err := g.generateRandomBranchName()
	if err != nil {
		log.Error("❌ Failed to generate random branch name: %v", err)
		return "", fmt.Errorf("failed to generate branch name: %w", err)
	}

	log.Info("🌿 Generated branch name: %s", branchName)

	// A follow-up on a job the lost state forgot arrives here as a new conversation.
	if g.appState.CleanupHold() != "" {
		if err := g.gitClient.StashAllChanges(heldWorkStashMessage); err != nil {
			log.Error("❌ Failed to stash uncommitted changes: %v", err)
			return "", fmt.Errorf("failed to keep uncommitted changes: %w", err)
		}
	}

	// Use the common branch switching logic to get to main and pull latest
	if _, err := g.resetAndPullDefaultBranch(); err != nil {
		log.Error("❌ Failed to reset and pull main: %v", err)
		return "", fmt.Errorf("failed to reset and pull main: %w", err)
	}

	// Create and checkout new branch
	if err := g.gitClient.CreateAndCheckoutBranch(branchName); err != nil {
		log.Error("❌ Failed to create and checkout new branch %s: %v", branchName, err)
		return "", fmt.Errorf("failed to create and checkout new branch %s: %w", branchName, err)
	}

	log.Info("✅ Successfully prepared for new conversation on branch: %s", branchName)
	log.Info("📋 Completed successfully - prepared for new conversation")
	return branchName, nil
}

// resetAndPullDefaultBranch is a helper that resets current branch, goes to main, and pulls latest.
// It returns the default branch name so callers don't have to look it up again.
func (g *GitUseCase) resetAndPullDefaultBranch() (string, error) {
	log.Info("📋 Starting to reset and pull default branch")

	// Step 1: Discard tracked edits, which can block the checkout. A turn cut short in the shared
	// checkout leaves them there, and a new conversation starts from the default branch anyway.
	if err := g.gitClient.ResetHard(); err != nil {
		log.Error("❌ Failed to reset hard: %v", err)
		return "", fmt.Errorf("failed to reset hard: %w", err)
	}

	// Step 2: Clean untracked files
	if err := g.gitClient.CleanUntracked(); err != nil {
		log.Error("❌ Failed to clean untracked files: %v", err)
		return "", fmt.Errorf("failed to clean untracked files: %w", err)
	}

	// Step 3: Get default branch and checkout to it
	defaultBranch, err := g.gitClient.GetDefaultBranch()
	if err != nil {
		log.Error("❌ Failed to get default branch: %v", err)
		return "", fmt.Errorf("failed to get default branch: %w", err)
	}

	if err := g.gitClient.CheckoutBranch(defaultBranch); err != nil {
		log.Error("❌ Failed to checkout default branch %s: %v", defaultBranch, err)
		return "", fmt.Errorf("failed to checkout default branch %s: %w", defaultBranch, err)
	}

	// Step 4: Fetch latest from origin and hard-reset to origin/<default-branch>.
	// This replaces the previous pull --rebase approach which could fail when local
	// and remote branches diverge (e.g. after force-pushes or failed rebases).
	if err := g.gitClient.FetchOrigin(); err != nil {
		log.Error("❌ Failed to fetch from origin: %v", err)
		return "", fmt.Errorf("failed to fetch from origin: %w", err)
	}

	g.gitClient.KeepCommitsNotOnOrigin(defaultBranch)
	originRef := fmt.Sprintf("origin/%s", defaultBranch)
	if err := g.gitClient.ResetHardToRef(originRef); err != nil {
		log.Error("❌ Failed to reset to %s: %v", originRef, err)
		return "", fmt.Errorf("failed to reset to %s: %w", originRef, err)
	}

	log.Info("✅ Successfully reset and pulled main")
	log.Info("📋 Completed successfully - reset and pulled main")
	return defaultBranch, nil
}

func (g *GitUseCase) generateRandomBranchName() (string, error) {
	log.Info("🎲 Generating random branch name")

	rng, err := codename.DefaultRNG()
	if err != nil {
		return "", fmt.Errorf("failed to create random generator: %w", err)
	}

	randomName := codename.Generate(rng, 0)
	timestamp := time.Now().Format("20060102-150405")
	finalBranchName := fmt.Sprintf("nairid/%s-%s", randomName, timestamp)

	log.Info("🎲 Generated random name: %s", finalBranchName)
	return finalBranchName, nil
}

func (g *GitUseCase) CleanupStaleBranches() error {
	log.Info("📋 Starting to cleanup stale nairid/eksecd branches")

	// Check if we're in repo mode
	repoContext := g.appState.GetRepositoryContext()
	if !repoContext.IsRepoMode {
		log.Info("📦 No-repo mode: Skipping branch cleanup")
		return nil
	}
	if g.cleanupHeld("stale branch cleanup") {
		return nil
	}

	// Get all local branches
	localBranches, err := g.gitClient.GetLocalBranches()
	if err != nil {
		log.Error("❌ Failed to get local branches: %v", err)
		return fmt.Errorf("failed to get local branches: %w", err)
	}

	// Get current branch to avoid deleting it
	currentBranch, err := g.gitClient.GetCurrentBranch()
	if err != nil {
		log.Error("❌ Failed to get current branch: %v", err)
		return fmt.Errorf("failed to get current branch: %w", err)
	}

	// Get default branch to avoid deleting it
	defaultBranch, err := g.gitClient.GetDefaultBranch()
	if err != nil {
		log.Error("❌ Failed to get default branch: %v", err)
		return fmt.Errorf("failed to get default branch: %w", err)
	}

	// Get all tracked job branches from app state
	trackedJobs := g.appState.GetAllJobs()
	trackedBranches := make(map[string]bool)
	for _, jobData := range trackedJobs {
		if jobData.BranchName != "" {
			trackedBranches[jobData.BranchName] = true
		}
	}

	// Filter branches for cleanup
	var branchesToDelete []string
	protectedBranches := []string{"main", "master", currentBranch, defaultBranch}

	for _, branch := range localBranches {
		// Only process nairid/ or legacy eksecd/ branches
		if !strings.HasPrefix(branch, "nairid/") && !strings.HasPrefix(branch, "eksecd/") {
			continue
		}

		// Skip protected branches
		isProtected := false
		for _, protected := range protectedBranches {
			if branch == protected {
				isProtected = true
				break
			}
		}
		if isProtected {
			log.Info("⚠️ Skipping protected branch: %s", branch)
			continue
		}

		// Skip tracked branches
		if trackedBranches[branch] {
			log.Info("⚠️ Skipping tracked branch: %s", branch)
			continue
		}

		// Skip pool worktree branches (managed by worktree pool)
		if strings.HasPrefix(branch, "nairid/pool-ready-") || strings.HasPrefix(branch, "eksecd/pool-ready-") {
			log.Info("⚠️ Skipping pool branch: %s", branch)
			continue
		}

		// This branch is stale - mark for deletion
		branchesToDelete = append(branchesToDelete, branch)
	}

	if len(branchesToDelete) == 0 {
		log.Info("✅ No stale nairid/eksecd branches found")
		log.Info("📋 Completed successfully - no stale branches to cleanup")
		return nil
	}

	log.Info("🧹 Found %d stale nairid/eksecd branches to delete", len(branchesToDelete))

	// Delete each stale branch. `git branch -D` writes .git/config and the branch
	// reflog, so it holds branchMu to avoid colliding with the pool's own branch
	// create/rename/delete (git does not retry a lock conflict).
	if g.worktreePool != nil {
		g.worktreePool.LockBranches()
	}
	deletedCount := 0
	for _, branch := range branchesToDelete {
		if err := g.gitClient.DeleteLocalBranch(branch); errors.Is(err, clients.ErrBranchNotOnGitHub) {
			continue
		} else if err != nil {
			log.Error("❌ Failed to delete stale branch %s: %v", branch, err)
			// Continue with other branches even if one fails
			continue
		}
		deletedCount++
		log.Info("🗑️ Deleted stale branch: %s", branch)
	}
	if g.worktreePool != nil {
		g.worktreePool.UnlockBranches()
	}

	log.Info("✅ Successfully deleted %d out of %d stale nairid branches", deletedCount, len(branchesToDelete))
	log.Info("📋 Completed successfully - cleaned up stale branches")
	return nil
}

// BranchExists checks if a branch exists locally
func (g *GitUseCase) BranchExists(branchName string) (bool, error) {
	log.Info("📋 Checking if branch %s exists", branchName)

	// Check if we're in repo mode
	repoContext := g.appState.GetRepositoryContext()
	if !repoContext.IsRepoMode {
		log.Info("📦 No-repo mode: Branch check returns false (no branches)")
		return false, nil
	}

	// Get all local branches
	localBranches, err := g.gitClient.GetLocalBranches()
	if err != nil {
		log.Error("❌ Failed to get local branches: %v", err)
		return false, fmt.Errorf("failed to get local branches: %w", err)
	}

	// Check if the branch is in the list
	for _, branch := range localBranches {
		if branch == branchName {
			log.Info("✅ Branch %s exists", branchName)
			return true, nil
		}
	}

	log.Info("ℹ️ Branch %s does not exist", branchName)
	return false, nil
}

// =============================================================================
// Worktree-based Concurrent Job Support
// =============================================================================

// GetWorktreeBasePath returns the base path for nairid worktrees.
// When a namespace is set, worktrees are isolated under ~/.nairi_worktrees/<namespace>/
// to prevent multiple nairid instances on the same machine from interfering with each other.
// If AGENT_EXEC_USER is set (managed mode), worktrees are stored in that user's home
// directory to ensure they persist on the mounted volume.
func (g *GitUseCase) GetWorktreeBasePath() (string, error) {
	home, err := agentHome()
	if err != nil {
		return "", err
	}
	inUse, _ := worktreeDirNames.inUse(home, g.namespace)
	return filepath.Join(home, inUse, g.namespace), nil
}

// NamespaceLockPath is the folder whose lock allows one nairid per namespace. It keeps the old name wherever the
// worktrees are, because older versions lock that one.
func (g *GitUseCase) NamespaceLockPath() (string, error) {
	home, err := agentHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, worktreeDirNames.old, g.namespace), nil
}

// WorktreeBasePaths is every folder this agent's worktrees may be in: GetWorktreeBasePath, then the one under the
// other name, which holds the jobs from before an upgrade or a rollback. The clean-ups delete in all of them, so the
// second one counts only as a folder of its own, reached through no link: it could lead to the first one or to
// another agent's.
func (g *GitUseCase) WorktreeBasePaths() ([]string, error) {
	home, err := agentHome()
	if err != nil {
		return nil, err
	}
	inUseName, otherName := worktreeDirNames.inUse(home, g.namespace)
	inUse := filepath.Join(home, inUseName, g.namespace)
	other := filepath.Join(home, otherName, g.namespace)
	for _, folder := range []string{filepath.Join(home, otherName), other} {
		if info, err := os.Lstat(folder); err != nil || !info.IsDir() {
			return []string{inUse}, nil
		}
	}
	if isSameFolder(inUse, other) {
		return []string{inUse}, nil
	}
	return []string{inUse, other}, nil
}

// isSameFolder says whether two paths lead to one folder on disk, through a link or a mount.
func isSameFolder(a, b string) bool {
	aInfo, aErr := os.Stat(a)
	bInfo, bErr := os.Stat(b)
	return aErr == nil && bErr == nil && os.SameFile(aInfo, bInfo)
}

// GetMaxConcurrency returns the max concurrency setting from environment
// Defaults to 1 (sequential processing) if not set
func (g *GitUseCase) GetMaxConcurrency() int {
	maxConcurrency := 1
	if envVal := os.Getenv("MAX_CONCURRENCY"); envVal != "" {
		if val, err := strconv.Atoi(envVal); err == nil && val > 0 {
			maxConcurrency = val
		}
	}
	return maxConcurrency
}

// ShouldUseWorktrees returns true if concurrent worktree mode should be used
func (g *GitUseCase) ShouldUseWorktrees() bool {
	return g.GetMaxConcurrency() > 1
}

// PrepareForNewConversationWithWorktree creates a worktree for a new conversation
// Returns (branchName, worktreePath, error)
// This is used when MAX_CONCURRENCY > 1 for concurrent job processing
//
// If a worktree pool is configured, this function will first try to acquire
// a pre-warmed worktree from the pool for instant assignment. If the pool
// is empty or acquisition fails, it falls back to synchronous creation.
//
// If a worktree already exists for the given jobID (e.g., due to message retries),
// it will be cleaned up first before creating/acquiring a new one.
func (g *GitUseCase) PrepareForNewConversationWithWorktree(jobID, conversationHint string) (string, string, error) {
	log.Info("📋 Starting to prepare worktree for new conversation (jobID: %s)", jobID)

	// Check if we're in repo mode
	repoContext := g.appState.GetRepositoryContext()
	if !repoContext.IsRepoMode {
		log.Info("📦 No-repo mode: Skipping worktree creation")
		return "", "", nil
	}
	g.InstallPushGuard()

	worktreeBasePath, err := g.GetWorktreeBasePath()
	if err != nil {
		log.Error("❌ Failed to get worktree base path: %v", err)
		return "", "", fmt.Errorf("failed to get worktree base path: %w", err)
	}
	basePaths, err := g.WorktreeBasePaths()
	if err != nil {
		return "", "", fmt.Errorf("failed to get the worktree base paths: %w", err)
	}
	for _, basePath := range basePaths {
		if err := g.clearExistingWorktree(jobID, filepath.Join(basePath, jobID)); err != nil {
			return "", "", err
		}
	}

	// Generate random branch name
	branchName, err := g.generateRandomBranchName()
	if err != nil {
		log.Error("❌ Failed to generate random branch name: %v", err)
		return "", "", fmt.Errorf("failed to generate branch name: %w", err)
	}

	log.Info("🌿 Generated branch name: %s", branchName)

	// Try to acquire from pool first (if pool is configured)
	if g.worktreePool != nil {
		worktreePath, err := g.worktreePool.Acquire(jobID, branchName)
		if err == nil {
			log.Info("🏊 Acquired worktree from pool: %s", worktreePath)
			return branchName, worktreePath, nil
		}
		if !errors.Is(err, ErrPoolEmpty) && !errors.Is(err, ErrWorktreeInvalid) {
			// Unexpected error - fail fast
			return "", "", fmt.Errorf("pool acquire failed: %w", err)
		}
		if errors.Is(err, ErrWorktreeInvalid) {
			log.Warn("⚠️ Pool worktree was invalid (likely stale after container restart), falling back to sync creation")
		} else {
			log.Info("ℹ️ Pool empty, creating worktree synchronously")
		}
	}

	// Fallback: create synchronously (existing logic)
	log.Info("🔨 Creating worktree synchronously...")

	// Reset main repo to default branch before creating worktree to prevent
	// cross-pollination of changes between worktrees. This ensures the main
	// repository is in a clean, known state when spawning new worktrees.
	// Lock the main repo mutex to prevent racing with the pool replenisher's
	// resetMainRepoToDefaultBranch() which would cause .git/index.lock conflicts.
	if g.worktreePool != nil {
		g.worktreePool.LockMainRepo()
	}
	// The reset already fetched origin, so the worktree below uses that fresh origin/<default-branch>.
	defaultBranch, resetErr := g.resetAndPullDefaultBranch()
	if g.worktreePool != nil {
		g.worktreePool.UnlockMainRepo()
	}
	if resetErr != nil {
		log.Error("❌ Failed to reset main repo to default branch before worktree creation: %v", resetErr)
		return "", "", fmt.Errorf("failed to reset main repo before worktree creation: %w", resetErr)
	}

	// Create base directory if it doesn't exist
	// Note: worktreeBasePath was already retrieved earlier for existing worktree check
	if err := clients.EnsureWorktreeBaseDir(worktreeBasePath); err != nil {
		log.Error("❌ Failed to create worktree base directory: %v", err)
		return "", "", fmt.Errorf("failed to create worktree base directory: %w", err)
	}

	worktreePath := filepath.Join(worktreeBasePath, jobID)

	// Serialize branch creation with the pool to avoid shared config and reflog lock conflicts.
	baseRef := fmt.Sprintf("origin/%s", defaultBranch)
	if g.worktreePool != nil {
		g.worktreePool.LockBranches()
	}
	err = g.gitClient.CreateWorktree(worktreePath, branchName, baseRef)
	if g.worktreePool != nil {
		g.worktreePool.UnlockBranches()
	}
	if err != nil {
		log.Error("❌ Failed to create worktree: %v", err)
		return "", "", fmt.Errorf("failed to create worktree: %w", err)
	}

	log.Info("✅ Successfully created worktree at %s for branch %s", worktreePath, branchName)
	return branchName, worktreePath, nil
}

// SetNamespace sets the per-instance namespace used to isolate worktree directories.
// Must be called before any worktree operations.
func (g *GitUseCase) SetNamespace(namespace string) {
	g.namespace = namespace
}

// SetWorktreePool sets the worktree pool for fast worktree acquisition
func (g *GitUseCase) SetWorktreePool(pool *WorktreePool) {
	g.worktreePool = pool
}

// GetWorktreePool returns the worktree pool (may be nil if not configured)
func (g *GitUseCase) GetWorktreePool() *WorktreePool {
	return g.worktreePool
}

// GetGitClient returns the underlying git client (for pool initialization)
func (g *GitUseCase) GetGitClient() *clients.GitClient {
	return g.gitClient
}

// PrepareWorktreeForJob validates and prepares an existing worktree for continuing a job
func (g *GitUseCase) PrepareWorktreeForJob(worktreePath, branchName string) error {
	log.Info("📋 Starting to prepare worktree for job: %s (branch: %s)", worktreePath, branchName)

	// Check if we're in repo mode
	repoContext := g.appState.GetRepositoryContext()
	if !repoContext.IsRepoMode {
		log.Info("📦 No-repo mode: Skipping worktree preparation")
		return nil
	}

	// Check if worktree exists
	if !g.gitClient.WorktreeExists(worktreePath) {
		log.Error("❌ Worktree does not exist at %s", worktreePath)
		return fmt.Errorf("worktree not found at %s", worktreePath)
	}

	// A recovered job's pull must not race the pool's initial fetch, which the start may not wait for.
	if g.worktreePool != nil {
		if err := g.worktreePool.waitForInitialFill(); err != nil {
			return err
		}
	}

	if err := g.unlinkFromDefaultBranch(worktreePath, branchName); err != nil {
		return err
	}

	// Pull latest changes in the worktree
	if err := g.gitClient.PullLatestInWorktree(worktreePath); err != nil {
		// Check if error is due to remote branch being deleted
		if strings.Contains(err.Error(), "remote branch deleted") {
			log.Warn("⚠️ Remote branch was deleted for worktree")
			return fmt.Errorf("remote branch deleted, cannot continue job: %w", err)
		}

		log.Error("❌ Failed to pull latest in worktree: %v", err)
		return fmt.Errorf("failed to pull latest in worktree: %w", err)
	}

	g.moveUntouchedJobToDefaultBranch(worktreePath, branchName)

	log.Info("✅ Successfully prepared worktree for job")
	return nil
}

// unlinkFromDefaultBranch clears the link to origin/<default> that job branches made before
// --no-track carry. Any other link stays. Origin is asked for its default branch only when the
// branch has a link.
func (g *GitUseCase) unlinkFromDefaultBranch(worktreePath, branchName string) error {
	upstream, err := g.gitClient.UpstreamOfBranchInWorktree(worktreePath, branchName)
	if err != nil {
		return fmt.Errorf("failed to read the link of branch %s: %w", branchName, err)
	}
	if upstream == "" {
		return nil
	}
	defaultBranch, err := g.gitClient.GetDefaultBranchInWorktree(worktreePath)
	if err != nil {
		return fmt.Errorf("failed to get default branch: %w", err)
	}
	if g.worktreePool != nil {
		g.worktreePool.LockBranches()
		defer g.worktreePool.UnlockBranches()
	}
	if _, err := g.gitClient.UnsetUpstreamIfInWorktree(worktreePath, branchName, "refs/remotes/origin/"+defaultBranch); err != nil {
		return fmt.Errorf("failed to unlink branch %s from %s: %w", branchName, defaultBranch, err)
	}
	return nil
}

// moveUntouchedJobToDefaultBranch does what the pull did while job branches followed the default
// branch: a job that is on its branch, clean, never pushed and without commits of its own starts the
// turn on the newest default branch. If git refuses, the folder stays as it is.
func (g *GitUseCase) moveUntouchedJobToDefaultBranch(worktreePath, branchName string) {
	current, upstream, err := g.gitClient.CurrentBranchAndUpstreamInWorktree(worktreePath)
	if err != nil {
		log.Warn("⚠️ Job folder %s stays where it is: %v", worktreePath, err)
		return
	}
	if current != branchName || upstream != "" {
		return
	}
	dirty, err := g.gitClient.HasUncommittedChangesInWorktree(worktreePath)
	if err != nil {
		log.Warn("⚠️ Job folder %s stays where it is: %v", worktreePath, err)
		return
	}
	if dirty {
		return
	}
	defaultBranch, err := g.gitClient.GetDefaultBranchInWorktree(worktreePath)
	if err != nil {
		log.Warn("⚠️ Job folder %s stays where it is: %v", worktreePath, err)
		return
	}
	if _, err := g.gitClient.FastForwardToOriginInWorktree(worktreePath, defaultBranch); err != nil {
		log.Warn("⚠️ Job folder %s stays where it is: %v", worktreePath, err)
	}
}

const stoppedWorkCommitMessage = "WIP: turn stopped"

// CommitStoppedWork is SaveJobWork with the commit message of a turn that was cut short. It returns
// the branch the job is on afterwards.
func (g *GitUseCase) CommitStoppedWork(worktreePath, branchName string) (string, error) {
	saved, err := g.SaveJobWork(worktreePath, branchName, stoppedWorkCommitMessage, nil)
	if saved.Branch == "" {
		return branchName, err
	}
	return saved.Branch, err
}

// branchToPush returns the branch the work in dir is pushed to: the checked-out one, or, when
// nairid may not push that one, a new job branch made at the same commit. Uncommitted work comes
// along, and the branch that was checked out is left as it is. It also returns the push target it
// learned, nil when it did not ask: the job's own branch needs no answer here, as its push asks.
func (g *GitUseCase) branchToPush(dir, currentBranch, jobBranch string) (string, *clients.PushTarget, error) {
	if currentBranch == jobBranch && clients.IsJobBranchName(currentBranch) {
		return currentBranch, nil, nil
	}
	target := g.gitClient.LearnPushTarget(dir)
	refusal := target.Allows(dir, currentBranch, jobBranch)
	if refusal == nil {
		return currentBranch, target, nil
	}
	newBranch, err := g.generateRandomBranchName()
	if err != nil {
		return "", nil, fmt.Errorf("failed to generate branch name: %w", err)
	}
	if err := g.gitClient.CreateAndCheckoutBranchInWorktree(dir, newBranch); err != nil {
		return "", nil, fmt.Errorf("failed to move the work off %q: %w", currentBranch, err)
	}
	log.Warn("🌿 %v; the work goes to the new branch %s", refusal, newBranch)
	return newBranch, target, nil
}

// CleanupJobWorktree removes the worktree for a completed or abandoned job
func (g *GitUseCase) CleanupJobWorktree(worktreePath, branchName string) error {
	log.Info("📋 Starting to cleanup job worktree: %s", worktreePath)

	// Check if we're in repo mode
	repoContext := g.appState.GetRepositoryContext()
	if !repoContext.IsRepoMode {
		log.Info("📦 No-repo mode: Skipping worktree cleanup")
		return nil
	}

	// Check if worktree exists
	if !g.gitClient.WorktreeExists(worktreePath) {
		log.Info("ℹ️ Worktree does not exist at %s - nothing to cleanup", worktreePath)
		return nil
	}

	// Remove worktree
	if err := g.gitClient.RemoveWorktree(worktreePath); err != nil {
		log.Error("❌ Failed to remove worktree: %v", err)
		return fmt.Errorf("failed to remove worktree: %w", err)
	}

	// Delete local branch if it still exists
	branchExists, err := g.BranchExists(branchName)
	if err != nil {
		log.Warn("⚠️ Failed to check if branch %s exists: %v", branchName, err)
		// Continue anyway - branch cleanup is best effort
	}

	if branchExists {
		if err := g.gitClient.DeleteLocalBranch(branchName); errors.Is(err, clients.ErrBranchNotOnGitHub) {
			log.Info("Kept branch %s", branchName)
		} else if err != nil {
			log.Warn("⚠️ Failed to delete local branch %s: %v", branchName, err)
			// Continue anyway - branch cleanup is best effort
		} else {
			log.Info("🗑️ Deleted local branch: %s", branchName)
		}
	}

	log.Info("✅ Successfully cleaned up job worktree: %s", worktreePath)
	return nil
}

// clearExistingWorktree makes room for a new worktree of jobID where an earlier one still is.
// This handles cases where start_conversation is sent multiple times for the same job
// (e.g., due to message retries or race conditions)
func (g *GitUseCase) clearExistingWorktree(jobID, path string) error {
	// A follow-up on a job the lost state forgot arrives here as a new conversation.
	if g.appState.CleanupHold() != "" {
		if _, err := g.keepExistingWorktree(path, ".kept-"); err != nil {
			log.Error("❌ Failed to keep existing worktree for jobID %s: %v", jobID, err)
			return fmt.Errorf("failed to keep existing worktree: %w", err)
		}
		return nil
	}
	if !g.gitClient.WorktreeExists(path) {
		return nil
	}
	log.Warn("⚠️ Worktree already exists for jobID %s at %s - cleaning up before creating new one", jobID, path)

	// Get the branch name from the existing worktree for cleanup
	branch, err := g.gitClient.GetCurrentBranchInWorktree(path)
	if err != nil {
		log.Warn("⚠️ Failed to get branch name from existing worktree: %v", err)
		branch = "" // Will skip branch deletion
	}
	if err := g.CleanupJobWorktree(path, branch); err != nil {
		log.Error("❌ Failed to cleanup existing worktree for jobID %s: %v", jobID, err)
		return fmt.Errorf("failed to cleanup existing worktree: %w", err)
	}
	log.Info("✅ Successfully cleaned up existing worktree for jobID %s", jobID)
	return nil
}

// keepExistingWorktree moves a worktree out of the way of a new one without losing what is in it.
func (g *GitUseCase) keepExistingWorktree(worktreePath, mark string) (keptPath string, err error) {
	if _, err := os.Lstat(worktreePath); os.IsNotExist(err) {
		return "", nil
	}
	keptPath = fmt.Sprintf("%s%s%d", worktreePath, mark, time.Now().UnixNano())
	log.Error("🛑 Keeping a worktree that is in the way of a new one: moving %s to %s", worktreePath, keptPath)
	if g.gitClient.WorktreeExists(worktreePath) && g.gitClient.MoveWorktree(worktreePath, keptPath) == nil {
		return keptPath, nil
	}
	if err := os.Rename(worktreePath, keptPath); err != nil {
		return "", err
	}
	// git refuses to add a worktree at a path it still has registered.
	if err := g.gitClient.PruneWorktrees(); err != nil {
		log.Warn("⚠️ Failed to prune worktrees after moving %s: %v", worktreePath, err)
	}
	return keptPath, nil
}

// A worktree a rebuild moved aside has oldFolderMark in its name and stays for oldFolderKeptFor.
const (
	oldFolderMark    = ".old-"
	oldFolderKeptFor = 24 * time.Hour
)

// keptRecently says whether a rebuild moved the folder aside less than oldFolderKeptFor ago.
func keptRecently(folderName string) bool {
	_, movedAt, kept := strings.Cut(folderName, oldFolderMark)
	nanos, err := strconv.ParseInt(movedAt, 10, 64)
	return kept && err == nil && time.Since(time.Unix(0, nanos)) < oldFolderKeptFor
}

// WaitForOrphanRemoval returns once no clean-up is removing a worktree it listed before its job was opened again.
func (g *GitUseCase) WaitForOrphanRemoval() {
	g.orphanMu.Lock()
	defer g.orphanMu.Unlock()
}

// cleanupHeld reports whether a lost state file is holding back the named cleanup.
func (g *GitUseCase) cleanupHeld(cleanupName string) bool {
	hold := g.appState.CleanupHold()
	if hold == "" {
		return false
	}
	log.Error("🛑 Skipping %s: %s", cleanupName, hold)
	return true
}

// CleanupStaleJobWorktrees removes job worktrees whose git links are broken. It needs the pool to be set.
func (g *GitUseCase) CleanupStaleJobWorktrees() error {
	if g.cleanupHeld("stale job worktree cleanup") {
		return nil
	}
	basePaths, err := g.WorktreeBasePaths()
	if err != nil {
		return fmt.Errorf("failed to get the worktree base paths: %w", err)
	}
	var errs []error
	for _, basePath := range basePaths {
		errs = append(errs, cleanupStaleJobWorktreesIn(basePath))
	}
	return errors.Join(errs...)
}

// CleanupOrphanedWorktrees removes worktrees that don't correspond to any tracked job
func (g *GitUseCase) CleanupOrphanedWorktrees() error {
	log.Info("📋 Starting to cleanup orphaned worktrees")

	// Check if we're in repo mode
	repoContext := g.appState.GetRepositoryContext()
	if !repoContext.IsRepoMode {
		log.Info("📦 No-repo mode: Skipping orphaned worktree cleanup")
		return nil
	}
	if g.cleanupHeld("orphaned worktree cleanup") {
		return nil
	}

	// Prune stale worktree entries first
	if err := g.gitClient.PruneWorktrees(); err != nil {
		log.Warn("⚠️ Failed to prune worktrees: %v", err)
		// Continue anyway
	}

	basePaths, err := g.WorktreeBasePaths()
	if err != nil {
		return fmt.Errorf("failed to get the worktree base paths: %w", err)
	}
	var errs []error
	for i, basePath := range basePaths {
		poolIsHere := i == 0
		errs = append(errs, g.cleanupOrphanedWorktreesIn(basePath, poolIsHere))
	}
	return errors.Join(errs...)
}

// cleanupOrphanedWorktreesIn removes the worktrees in worktreeBasePath that no tracked job has. Spare worktrees
// are left to the pool where it works, and removed anywhere else: they hold no job's work.
func (g *GitUseCase) cleanupOrphanedWorktreesIn(worktreeBasePath string, poolIsHere bool) error {
	// Check if worktree directory exists
	if _, err := os.Stat(worktreeBasePath); os.IsNotExist(err) {
		log.Info("ℹ️ Worktree base directory doesn't exist - nothing to cleanup")
		return nil
	}

	// List all directories in worktree base path
	entries, err := os.ReadDir(worktreeBasePath)
	if err != nil {
		log.Error("❌ Failed to read worktree directory: %v", err)
		return fmt.Errorf("failed to read worktree directory: %w", err)
	}

	// Get all tracked jobs
	trackedJobs := g.appState.GetAllJobs()
	trackedWorktrees := make(map[string]bool)
	var trackedPaths []string // the state may name a worktree by another path than the one scanned here
	for _, jobData := range trackedJobs {
		if jobData.WorktreePath != "" {
			trackedWorktrees[jobData.WorktreePath] = true
			trackedPaths = append(trackedPaths, jobData.WorktreePath)
		}
	}

	// Identify orphaned worktrees
	orphanedCount := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		// Skip pool-* directories - these are managed by the worktree pool
		// and will be reclaimed or cleaned up by the pool itself
		if poolIsHere && strings.HasPrefix(entry.Name(), "pool-") {
			log.Debug("⏭️ Skipping pool worktree: %s (managed by pool)", entry.Name())
			continue
		}

		worktreePath := filepath.Join(worktreeBasePath, entry.Name())
		if !trackedWorktrees[worktreePath] && !slices.ContainsFunc(trackedPaths, func(tracked string) bool {
			return isSameFolder(tracked, worktreePath)
		}) {
			if !keptRecently(entry.Name()) && g.removeOrphanedWorktree(entry.Name(), worktreePath) {
				orphanedCount++
			}
		}
	}

	log.Info("✅ Cleaned up %d orphaned worktrees", orphanedCount)
	return nil
}

// removeOrphanedWorktree removes a worktree unless a message has opened its job again since the jobs were listed.
func (g *GitUseCase) removeOrphanedWorktree(jobID, worktreePath string) bool {
	g.orphanMu.Lock()
	defer g.orphanMu.Unlock()
	if _, reopened := g.appState.GetJobData(jobID); reopened {
		return false
	}
	log.Info("🗑️ Found orphaned worktree: %s", worktreePath)
	if err := g.gitClient.RemoveWorktree(worktreePath); err != nil {
		// git refuses a worktree it no longer has registered. Drop the folder, or it stays on disk forever.
		log.Warn("⚠️ Failed to remove orphaned worktree via git %s: %v, falling back to os.RemoveAll", worktreePath, err)
		if rmErr := os.RemoveAll(worktreePath); rmErr != nil {
			log.Warn("⚠️ Failed to remove orphaned worktree directory %s: %v", worktreePath, rmErr)
			return false
		}
	}
	return true
}

// WorktreeExists checks if a worktree exists at the given path
func (g *GitUseCase) WorktreeExists(worktreePath string) bool {
	return g.gitClient.WorktreeExists(worktreePath)
}
