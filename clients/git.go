package clients

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"nairid/core/log"

	"github.com/cenkalti/backoff/v4"
)

type GitClient struct {
	getRepoPath func() string // Function to get repository path (allows lazy evaluation)
}

// WorktreeInfo contains information about a git worktree
type WorktreeInfo struct {
	Path   string
	Branch string
	Commit string
}

func NewGitClient() *GitClient {
	return &GitClient{
		getRepoPath: func() string { return "" }, // Default: no repo path
	}
}

// SetRepoPathProvider sets the function that provides the repository path
func (g *GitClient) SetRepoPathProvider(provider func() string) {
	g.getRepoPath = provider
}

// setWorkDir sets the working directory for a git command if a repo path is configured
func (g *GitClient) setWorkDir(cmd *exec.Cmd) {
	if repoPath := g.getRepoPath(); repoPath != "" {
		cmd.Dir = repoPath
	}
}

// isRateLimitError checks if an error is a GitHub API rate limit error
func isRateLimitError(err error, output string) bool {
	if err == nil {
		return false
	}

	errStr := strings.ToLower(err.Error())
	outputStr := strings.ToLower(output)

	rateLimitPatterns := []string{
		"rate limit",
		"secondary rate limit",
		"abuse detection",
	}

	for _, pattern := range rateLimitPatterns {
		if strings.Contains(errStr, pattern) || strings.Contains(outputStr, pattern) {
			return true
		}
	}

	return false
}

// isRecoverableGHError checks if an error is a recoverable GitHub API error that should be retried
func isRecoverableGHError(err error, output string) bool {
	if err == nil {
		return false
	}

	if isRateLimitError(err, output) {
		return true
	}

	errStr := strings.ToLower(err.Error())
	outputStr := strings.ToLower(output)

	recoverablePatterns := []string{
		"timeout",
		"i/o timeout",
		"connection timeout",
		"dial tcp",
		"context deadline exceeded",
	}

	for _, pattern := range recoverablePatterns {
		if strings.Contains(errStr, pattern) || strings.Contains(outputStr, pattern) {
			return true
		}
	}

	return false
}

// executeWithRetry executes a GitHub CLI command with exponential backoff for recoverable errors.
// Rate limit errors use a longer backoff (up to 10 minutes) since GitHub rate limits reset on longer windows.
func (g *GitClient) executeWithRetry(cmd *exec.Cmd, operationName string) ([]byte, error) {
	var output []byte
	var err error
	var rateLimitDetected bool

	retryBackoff := backoff.NewExponentialBackOff()
	retryBackoff.InitialInterval = 2 * time.Second
	retryBackoff.MaxInterval = 30 * time.Second
	retryBackoff.MaxElapsedTime = 2 * time.Minute
	retryBackoff.Multiplier = 2

	retryOperation := func() error {
		output, err = cmd.CombinedOutput()

		if err != nil && isRecoverableGHError(err, string(output)) {
			// On first rate limit detection, extend the backoff parameters
			if !rateLimitDetected && isRateLimitError(err, string(output)) {
				rateLimitDetected = true
				retryBackoff.MaxInterval = 60 * time.Second
				retryBackoff.MaxElapsedTime = 10 * time.Minute
				log.Info("⏳ GitHub API rate limit detected for %s, extending retry window to 10 minutes...", operationName)
			} else {
				log.Info("⏳ GitHub API recoverable error detected for %s, retrying...", operationName)
			}
			cmd = rebuildCommand(cmd)
			return err // This will trigger a retry
		}

		return nil // Success or non-recoverable error, stop retrying
	}

	retryErr := backoff.Retry(retryOperation, retryBackoff)
	if retryErr != nil {
		// If we still have the original error, use it
		if err != nil {
			return output, err
		}
		return output, retryErr
	}

	return output, err
}

func (g *GitClient) CheckoutBranch(branchName string) error {
	log.Info("📋 Starting to checkout branch: %s", branchName)

	cmd := newRepoCommand("git", "checkout", branchName)
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Git checkout failed for branch %s: %v\nOutput: %s", branchName, err, string(output))
		return fmt.Errorf("git checkout failed: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully checked out branch: %s", branchName)
	log.Info("📋 Completed successfully - checked out branch")
	return nil
}

func (g *GitClient) PullLatest() error {
	log.Info("📋 Starting to pull latest changes")

	args, err := pullArgs(g.getRepoPath())
	if err != nil {
		return err
	}
	cmd := newRepoCommand("git", args...)
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		outputStr := strings.ToLower(string(output))

		// Check if error is due to no upstream branch configured
		// This happens when branch hasn't been pushed to remote yet
		if strings.Contains(outputStr, "no tracking information") ||
			strings.Contains(outputStr, "no upstream branch") ||
			strings.Contains(outputStr, "there is no tracking information for the current branch") {
			log.Info("ℹ️ No remote branch exists yet - nothing to pull")
			log.Info("📋 Completed successfully - no remote branch to pull from")
			return nil
		}

		// Check if error is due to remote branch being deleted
		// This happens when branch was pushed but later deleted remotely (e.g., after PR merge)
		if strings.Contains(outputStr, "no such ref was fetched") ||
			strings.Contains(outputStr, "couldn't find remote ref") {
			// Check if branch was ever pushed (has upstream tracking)
			hasPushed, trackErr := g.HasUpstreamTracking()
			if trackErr != nil {
				log.Warn("⚠️ Failed to check upstream tracking: %v", trackErr)
			}

			if !hasPushed {
				// Branch was never pushed - this is not an error, just nothing to pull
				log.Info("ℹ️ Branch has no upstream - never pushed, nothing to pull")
				return nil
			}

			// Branch was pushed but now deleted on remote
			log.Warn("⚠️ Remote branch has been deleted - this may indicate the PR was merged or branch was manually removed")
			return fmt.Errorf("remote branch deleted: %w", err)
		}

		if conflictErr := undoStoppedRebase(g.getRepoPath(), output); conflictErr != nil {
			return conflictErr
		}

		log.Error("❌ Git pull failed: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("git pull failed: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully pulled latest changes")
	log.Info("📋 Completed successfully - pulled latest changes")
	return nil
}

func (g *GitClient) ResetHard() error {
	log.Info("📋 Starting to reset hard to HEAD")

	// Check if repository has any commits first
	// In a fresh repository with no commits, HEAD doesn't exist and reset will fail
	hasCommits, err := g.hasCommits()
	if err != nil {
		log.Error("❌ Failed to check if repository has commits: %v", err)
		return fmt.Errorf("failed to check if repository has commits: %w", err)
	}

	if !hasCommits {
		log.Info("ℹ️ Repository has no commits yet - skipping reset")
		log.Info("📋 Completed successfully - skipped reset (empty repository)")
		return nil
	}

	cmd := newRepoCommand("git", "reset", "--hard", "HEAD")
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Git reset hard failed: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("git reset hard failed: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully reset hard to HEAD")
	log.Info("📋 Completed successfully - reset hard")
	return nil
}

// ResetHardToRef resets the current branch to the specified ref (e.g., "origin/main").
func (g *GitClient) ResetHardToRef(ref string) error {
	log.Info("📋 Starting to reset hard to ref: %s", ref)

	cmd := newRepoCommand("git", "reset", "--hard", ref)
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Git reset hard to ref failed: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("git reset hard to ref failed: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully reset hard to ref: %s", ref)
	return nil
}

// hasCommits checks if the repository has any commits
func (g *GitClient) hasCommits() (bool, error) {
	// Use git rev-parse --verify HEAD to check if HEAD exists
	// This will return an error if there are no commits
	cmd := newRepoCommand("git", "rev-parse", "--verify", "HEAD")
	g.setWorkDir(cmd)
	err := cmd.Run()

	// If command succeeds, HEAD exists (repository has commits)
	// If it fails, HEAD doesn't exist (empty repository)
	return err == nil, nil
}

// HasUpstreamTracking checks if the current branch has upstream tracking configured.
// Returns true if the branch has been pushed and is tracking a remote branch.
func (g *GitClient) HasUpstreamTracking() (bool, error) {
	cmd := newRepoCommand("git", "rev-parse", "--abbrev-ref", "@{u}")
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		outputStr := strings.ToLower(string(output))
		// These errors indicate no upstream is configured (branch never pushed)
		if strings.Contains(outputStr, "no upstream") ||
			strings.Contains(outputStr, "does not point to a branch") ||
			strings.Contains(outputStr, "no such branch") {
			return false, nil
		}
		// Other errors are actual failures
		return false, fmt.Errorf("failed to check upstream tracking: %w", err)
	}

	// If we got output without error, upstream exists
	return strings.TrimSpace(string(output)) != "", nil
}

// HasUpstreamTrackingInWorktree checks if the current branch in a worktree has upstream tracking.
func (g *GitClient) HasUpstreamTrackingInWorktree(worktreePath string) (bool, error) {
	cmd := newRepoCommand("git", "rev-parse", "--abbrev-ref", "@{u}")
	cmd.Dir = worktreePath
	output, err := cmd.CombinedOutput()

	if err != nil {
		outputStr := strings.ToLower(string(output))
		// These errors indicate no upstream is configured (branch never pushed)
		if strings.Contains(outputStr, "no upstream") ||
			strings.Contains(outputStr, "does not point to a branch") ||
			strings.Contains(outputStr, "no such branch") {
			return false, nil
		}
		// Other errors are actual failures
		return false, fmt.Errorf("failed to check upstream tracking in worktree: %w", err)
	}

	// If we got output without error, upstream exists
	return strings.TrimSpace(string(output)) != "", nil
}

// pullArgs pulls a branch that follows another one as before. A branch that follows none is pulled
// from its namesake on origin, which a plain pull would skip.
func pullArgs(dir string) ([]string, error) {
	branch, err := currentBranchIn(dir)
	if err != nil {
		return nil, err
	}
	if branch == "" {
		return []string{"pull", "--rebase"}, nil
	}
	upstream, err := branchUpstreamIn(dir, branch)
	if err != nil {
		return nil, err
	}
	if upstream != "" {
		return []string{"pull", "--rebase"}, nil
	}
	return []string{"pull", "--rebase", "origin", "refs/heads/" + branch}, nil
}

// ErrPullConflict: the pull stopped on a conflict between the folder's commits that are not on GitHub
// and new commits of its branch on GitHub. The rebase was undone, so the folder is as before the pull.
var ErrPullConflict = errors.New("the job's commits conflict with new commits on its branch on GitHub")

// ErrPullNotUndone: a pull in the folder stopped on a conflict, and undoing it failed, so the folder is
// still in the middle of a rebase. No turn runs there until the undo works.
var ErrPullNotUndone = errors.New("a pull in the folder stopped and could not be undone")

// UndoStoppedPullIn undoes a pull in dir that stopped, for example one whose undo failed before. It
// returns nil when no pull stopped there, ErrPullConflict when it was undone, ErrPullNotUndone otherwise.
func (g *GitClient) UndoStoppedPullIn(dir string) error {
	return undoStoppedRebase(dir, nil)
}

// undoStoppedRebase runs after a failed pull in dir. A rebase it left stopped is undone, so no folder
// stays in the middle of one, and ErrPullConflict is returned. When the undo fails, ErrPullNotUndone is
// returned instead, so no turn runs in that folder. Git's output goes to the log only. It returns nil
// when no rebase was left.
func undoStoppedRebase(dir string, pullOutput []byte) error {
	paths, err := repoGitOutput(dir, "rev-parse", "--git-path", "rebase-merge", "--git-path", "rebase-apply")
	if err != nil {
		return nil
	}
	stopped := false
	for _, path := range strings.Split(paths, "\n") {
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		if _, err := os.Stat(path); err == nil {
			stopped = true
		}
	}
	if !stopped {
		return nil
	}
	log.Warn("⚠️ The pull in %s stopped on a conflict; undoing it\nOutput: %s", dir, string(pullOutput))
	abort := newRepoCommand("git", "rebase", "--abort")
	abort.Dir = dir
	if output, err := abort.CombinedOutput(); err != nil {
		log.Error("❌ Failed to undo the stopped pull in %s: %v\nOutput: %s", dir, err, string(output))
		return ErrPullNotUndone
	}
	return ErrPullConflict
}

// currentBranchIn returns "" when HEAD is detached.
func currentBranchIn(dir string) (string, error) {
	cmd := newRepoCommand("git", "branch", "--show-current")
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("failed to get current branch: %w\nOutput: %s", err, string(output))
	}
	return strings.TrimSpace(string(output)), nil
}

// branchUpstreamIn reads the link from config, so it still answers after a fetch --prune removed
// the remote-tracking ref the link names.
func branchUpstreamIn(dir, branchName string) (string, error) {
	cmd := newRepoCommand("git", "for-each-ref", "--format=%(upstream)", "refs/heads/"+branchName)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("failed to read the upstream of %s: %w\nOutput: %s", branchName, err, string(output))
	}
	return strings.TrimSpace(string(output)), nil
}

// CurrentBranchAndUpstreamInWorktree returns the checked-out branch and the branch it follows,
// like "refs/remotes/origin/main". Each is "" when there is none.
func (g *GitClient) CurrentBranchAndUpstreamInWorktree(worktreePath string) (string, string, error) {
	branch, err := currentBranchIn(worktreePath)
	if err != nil || branch == "" {
		return "", "", err
	}
	upstream, err := branchUpstreamIn(worktreePath, branch)
	if err != nil {
		return "", "", err
	}
	return branch, upstream, nil
}

// UpstreamOfBranchInWorktree returns the branch that branchName follows, like
// "refs/remotes/origin/main", or "" when there is none.
func (g *GitClient) UpstreamOfBranchInWorktree(worktreePath, branchName string) (string, error) {
	return branchUpstreamIn(worktreePath, branchName)
}

// UnsetUpstreamIfInWorktree clears branchName's link when it follows upstream, like
// "refs/remotes/origin/main", and leaves any other link alone. It reports whether it cleared the link.
func (g *GitClient) UnsetUpstreamIfInWorktree(worktreePath, branchName, upstream string) (bool, error) {
	current, err := branchUpstreamIn(worktreePath, branchName)
	if err != nil {
		return false, err
	}
	if current != upstream {
		return false, nil
	}
	cmd := newRepoCommand("git", "branch", "--unset-upstream", branchName)
	cmd.Dir = worktreePath
	if output, err := cmd.CombinedOutput(); err != nil {
		return false, fmt.Errorf("failed to unset the upstream of %s: %w\nOutput: %s", branchName, err, string(output))
	}
	log.Info("✂️ Branch %s no longer follows %s", branchName, upstream)
	return true, nil
}

// StashAllChanges saves tracked edits and untracked files on the stash, the same files
// ResetHard and CleanUntracked discard. With nothing to save it does nothing.
func (g *GitClient) StashAllChanges(message string) error {
	cmd := newRepoCommand("git", "stash", "push", "--include-untracked", "--message", message)
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()
	if err != nil {
		log.Error("❌ Git stash failed: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("git stash failed: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Git stash finished: %s", strings.TrimSpace(string(output)))
	return nil
}

func (g *GitClient) CleanUntracked() error {
	log.Info("📋 Starting to clean untracked files")

	cmd := newRepoCommand("git", "clean", "-fd")
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Git clean failed: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("git clean failed: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully cleaned untracked files")
	log.Info("📋 Completed successfully - cleaned untracked files")
	return nil
}

func (g *GitClient) AddAll() error {
	log.Info("📋 Starting to add all changes")

	cmd := newRepoCommand("git", "add", ".")
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Git add failed: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("git add failed: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully added all changes")
	log.Info("📋 Completed successfully - added all changes")
	return nil
}

func (g *GitClient) Commit(message string) error {
	log.Info("📋 Starting to commit with message: %s", message)

	cmd := newRepoCommand("git", "commit", "-m", message)
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Git commit failed with message '%s': %v\nOutput: %s", message, err, string(output))
		return fmt.Errorf("git commit failed: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully committed changes")
	log.Info("📋 Completed successfully - committed changes")
	return nil
}

// PushBranch pushes branchName. jobBranch is the branch nairid made for the job; when the default
// branch cannot be checked, only that one is pushed.
func (g *GitClient) PushBranch(branchName, jobBranch string) error {
	log.Info("📋 Starting to push branch: %s", branchName)

	output, err := g.pushBranch(context.Background(), g.getRepoPath(), branchName, jobBranch, nil)

	if err != nil {
		log.Error("❌ Git push failed for branch %s: %v\nOutput: %s", branchName, err, string(output))
		return fmt.Errorf("git push failed: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully pushed branch: %s", branchName)
	log.Info("📋 Completed successfully - pushed branch")
	return nil
}

func (g *GitClient) CreatePullRequest(title, body, baseBranch string) (string, error) {
	log.Info("📋 Starting to create pull request: %s", title)

	// Validate and truncate PR title if necessary
	validationResult := ValidateAndTruncatePRTitle(title, body)

	// If title was truncated, prepend overflow to description
	finalBody := body
	if validationResult.DescriptionPrefix != "" {
		log.Warn("⚠️ PR title exceeded %d characters, truncating to '%s' and moving overflow to description",
			MaxGitHubPRTitleLength, validationResult.Title)
		finalBody = validationResult.DescriptionPrefix + body
	}

	cmd := newRepoCommand("gh", "pr", "create", "--title", validationResult.Title, "--body", finalBody, "--base", baseBranch)
	g.setWorkDir(cmd)
	output, err := g.executeWithRetry(cmd, "create pull request")

	if err != nil {
		log.Error("❌ GitHub PR creation failed for title '%s': %v\nOutput: %s", validationResult.Title, err, string(output))
		return "", fmt.Errorf("github pr creation failed: %w\nOutput: %s", err, string(output))
	}

	// The output contains the PR URL
	prURL := strings.TrimSpace(string(output))

	log.Info("✅ Successfully created pull request: %s", validationResult.Title)
	log.Info("📋 Completed successfully - created pull request")
	return prURL, nil
}

func (g *GitClient) GetPRURL(branchName string) (string, error) {
	log.Info("📋 Starting to get PR URL for branch: %s", branchName)

	cmd := newRepoCommand("gh", "pr", "view", branchName, "--json", "url", "--jq", ".url")
	g.setWorkDir(cmd)
	output, err := g.executeWithRetry(cmd, "get PR URL")

	if err != nil {
		log.Error("❌ Failed to get PR URL for branch %s: %v\nOutput: %s", branchName, err, string(output))
		return "", fmt.Errorf("failed to get PR URL: %w\nOutput: %s", err, string(output))
	}

	prURL := strings.TrimSpace(string(output))

	log.Info("✅ Successfully got PR URL: %s", prURL)
	log.Info("📋 Completed successfully - got PR URL")
	return prURL, nil
}

func (g *GitClient) GetCurrentBranch() (string, error) {
	log.Info("📋 Starting to get current branch")

	cmd := newRepoCommand("git", "branch", "--show-current")
	g.setWorkDir(cmd)
	stdout, output, err := stdoutAndAll(cmd)

	if err != nil {
		log.Error("❌ Failed to get current branch: %v\nOutput: %s", err, string(output))
		return "", fmt.Errorf("failed to get current branch: %w\nOutput: %s", err, string(output))
	}

	branch := strings.TrimSpace(string(stdout))

	// When in detached HEAD state, git branch --show-current returns an empty string
	// without an error. We need to detect this and return an error since many operations
	// (like git push) require a valid branch name.
	if branch == "" {
		log.Error("❌ Repository is in detached HEAD state (no branch checked out)")
		return "", fmt.Errorf("repository is in detached HEAD state: no branch is currently checked out. This can happen after checking out a specific commit. Please checkout a branch first")
	}

	log.Info("✅ Current branch: %s", branch)
	log.Info("📋 Completed successfully - got current branch")
	return branch, nil
}

func (g *GitClient) GetDefaultBranch() (string, error) {
	log.Info("📋 Starting to determine default branch")

	// Run git remote show origin to get HEAD branch information
	cmd := newRepoCommand("git", "remote", "show", "origin")
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()
	if err != nil {
		log.Error("❌ Failed to run git remote show origin: %v\nOutput: %s", err, string(output))
		return "", fmt.Errorf("failed to get remote information: %w\nOutput: %s", err, string(output))
	}

	// Parse the output to find the HEAD branch line
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		trimmedLine := strings.TrimSpace(line)
		if strings.HasPrefix(trimmedLine, "HEAD branch:") {
			// Extract branch name after "HEAD branch: "
			parts := strings.SplitN(trimmedLine, ":", 2)
			if len(parts) != 2 {
				log.Error("❌ Unexpected format in remote show output: %s", trimmedLine)
				return "", fmt.Errorf("unexpected format in remote show output: %s", trimmedLine)
			}

			branchName := strings.TrimSpace(parts[1])
			log.Info("✅ Default branch from remote: %s", branchName)
			log.Info("📋 Completed successfully - got default branch from remote")
			return branchName, nil
		}
	}

	log.Error("❌ Could not find HEAD branch in remote show output")
	return "", fmt.Errorf("could not determine default branch from remote show output")
}

func (g *GitClient) CreateAndCheckoutBranch(branchName string) error {
	log.Info("📋 Starting to create and checkout branch: %s", branchName)

	cmd := newRepoCommand("git", "checkout", "--no-track", "-b", branchName)
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Git checkout -b failed for branch %s: %v\nOutput: %s", branchName, err, string(output))
		return fmt.Errorf("git checkout -b failed: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully created and checked out branch: %s", branchName)
	log.Info("📋 Completed successfully - created and checked out branch")
	return nil
}

func (g *GitClient) IsGitRepository() error {
	log.Info("📋 Starting to check if current directory is a Git repository")

	cmd := newRepoCommand("git", "rev-parse", "--git-dir")
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Not a Git repository: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("not a git repository: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Current directory is a Git repository")
	log.Info("📋 Completed successfully - validated Git repository")
	return nil
}

func (g *GitClient) IsGitRepositoryRoot() error {
	log.Info("📋 Starting to check if target directory is the Git repository root")

	cmd := newRepoCommand("git", "rev-parse", "--show-toplevel")
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to get Git repository root: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("failed to get git repository root: %w\nOutput: %s", err, string(output))
	}

	gitRoot := strings.TrimSpace(string(output))

	// Get the target directory to compare against git root
	// If repo path is configured, use that; otherwise use current working directory
	targetDir := g.getRepoPath()
	if targetDir == "" {
		var err error
		targetDir, err = os.Getwd()
		if err != nil {
			log.Error("❌ Failed to get current working directory: %v", err)
			return fmt.Errorf("failed to get current working directory: %w", err)
		}
	}

	if gitRoot != targetDir {
		log.Error("❌ Not at Git repository root. Target: %s, Git root: %s", targetDir, gitRoot)
		return fmt.Errorf(
			"nairid must be run from the Git repository root directory. Target: %s, Git root: %s",
			targetDir,
			gitRoot,
		)
	}

	log.Info("✅ Target directory is the Git repository root")
	log.Info("📋 Completed successfully - validated Git repository root")
	return nil
}

func (g *GitClient) HasRemoteRepository() error {
	log.Info("📋 Starting to check for remote repository")

	cmd := newRepoCommand("git", "remote", "-v")
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to check remotes: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("failed to check git remotes: %w\nOutput: %s", err, string(output))
	}

	remotes := strings.TrimSpace(string(output))
	if remotes == "" {
		log.Error("❌ No remote repositories configured")
		return fmt.Errorf("no remote repositories configured")
	}

	log.Info("✅ Remote repository found")
	log.Info("📋 Completed successfully - validated remote repository")
	return nil
}

func (g *GitClient) IsGitHubCLIAvailable() error {
	log.Info("📋 Starting to check GitHub CLI availability")

	// Check if gh command exists
	cmd := newRepoCommand("gh", "--version")
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ GitHub CLI not found: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("github cli (gh) not found: %w\nOutput: %s", err, string(output))
	}

	// Check if gh is authenticated
	cmd = newRepoCommand("gh", "auth", "status")
	g.setWorkDir(cmd)
	output, err = cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ GitHub CLI not authenticated: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("github cli not authenticated (run 'gh auth login'): %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ GitHub CLI is available and authenticated")
	log.Info("📋 Completed successfully - validated GitHub CLI")
	return nil
}

func (g *GitClient) HasUncommittedChanges() (bool, error) {
	log.Info("📋 Starting to check for uncommitted changes")

	// Check for staged and unstaged changes
	cmd := newRepoCommand("git", "status", "--porcelain")
	g.setWorkDir(cmd)
	stdout, output, err := stdoutAndAll(cmd)

	if err != nil {
		log.Error("❌ Failed to check git status: %v\nOutput: %s", err, string(output))
		return false, fmt.Errorf("failed to check git status: %w\nOutput: %s", err, string(output))
	}

	statusOutput := strings.TrimSpace(string(stdout))
	hasChanges := statusOutput != ""

	if hasChanges {
		log.Info("✅ Found uncommitted changes")
		log.Info("📄 Git status output: %s", statusOutput)
	} else {
		log.Info("✅ No uncommitted changes found")
	}

	log.Info("📋 Completed successfully - checked for uncommitted changes")
	return hasChanges, nil
}

func (g *GitClient) HasExistingPR(branchName string) (bool, error) {
	log.Info("📋 Starting to check for existing PR for branch: %s", branchName)

	// Use GitHub CLI to list PRs for the current branch
	cmd := newRepoCommand("gh", "pr", "list", "--head", branchName, "--json", "number")
	g.setWorkDir(cmd)
	output, err := g.executeWithRetry(cmd, "check existing PR")

	if err != nil {
		log.Error("❌ Failed to check for existing PR for branch %s: %v\nOutput: %s", branchName, err, string(output))
		return false, fmt.Errorf("failed to check for existing PR: %w\nOutput: %s", err, string(output))
	}

	// If output is "[]" (empty JSON array), no PRs exist for this branch
	outputStr := strings.TrimSpace(string(output))
	hasPR := outputStr != "[]" && outputStr != ""

	if hasPR {
		log.Info("✅ Found existing PR for branch: %s", branchName)
	} else {
		log.Info("✅ No existing PR found for branch: %s", branchName)
	}

	log.Info("📋 Completed successfully - checked for existing PR")
	return hasPR, nil
}

func (g *GitClient) GetLatestCommitHash() (string, error) {
	log.Info("📋 Starting to get latest commit hash")

	cmd := newRepoCommand("git", "rev-parse", "HEAD")
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to get latest commit hash: %v\nOutput: %s", err, string(output))
		return "", fmt.Errorf("failed to get latest commit hash: %w\nOutput: %s", err, string(output))
	}

	commitHash := strings.TrimSpace(string(output))
	log.Info("✅ Latest commit hash: %s", commitHash)
	log.Info("📋 Completed successfully - got latest commit hash")
	return commitHash, nil
}

var urlCredentialsRe = regexp.MustCompile(`(https?://)[^/@\s]+@`)

func RedactURLCredentials(s string) string {
	return urlCredentialsRe.ReplaceAllString(s, "$1")
}

// getRawRemoteURL gets the remote URL without any conversion (for error messages)
func (g *GitClient) getRawRemoteURL() (string, error) {
	log.Info("📋 Starting to get raw remote URL")

	cmd := newRepoCommand("git", "remote", "get-url", "origin")
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to get raw remote URL: %v\nOutput: %s", err, string(output))
		return "", fmt.Errorf("failed to get raw remote URL: %w\nOutput: %s", err, string(output))
	}

	rawRemoteURL := strings.TrimSpace(string(output))
	log.Info("✅ Raw remote URL: %s", RedactURLCredentials(rawRemoteURL))
	log.Info("📋 Completed successfully - got raw remote URL")
	return rawRemoteURL, nil
}

func (g *GitClient) GetRemoteURL() (string, error) {
	log.Info("📋 Starting to get remote URL")

	cmd := newRepoCommand("git", "remote", "get-url", "origin")
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to get remote URL: %v\nOutput: %s", err, string(output))
		return "", fmt.Errorf("failed to get remote URL: %w\nOutput: %s", err, string(output))
	}

	remoteURL := strings.TrimSpace(string(output))

	// Convert SSH URL to HTTPS if needed for GitHub links
	if strings.HasPrefix(remoteURL, "git@github.com:") {
		// Convert git@github.com:owner/repo.git to https://github.com/owner/repo
		remoteURL = strings.Replace(remoteURL, "git@github.com:", "https://github.com/", 1)
		remoteURL = strings.TrimSuffix(remoteURL, ".git")
	} else if strings.HasSuffix(remoteURL, ".git") {
		// Remove .git suffix from HTTPS URLs
		remoteURL = strings.TrimSuffix(remoteURL, ".git")
	}

	log.Info("✅ Remote URL: %s", RedactURLCredentials(remoteURL))
	log.Info("📋 Completed successfully - got remote URL")
	return remoteURL, nil
}

func (g *GitClient) GetRepositoryIdentifier() (string, error) {
	log.Info("📋 Starting to get repository identifier")

	remoteURL, err := g.GetRemoteURL()
	if err != nil {
		log.Error("❌ Failed to get remote URL: %v", err)
		return "", fmt.Errorf("failed to get remote URL: %w", err)
	}

	// Extract the repository identifier from the URL (e.g., "github.com/owner/repo")
	if !strings.HasPrefix(remoteURL, "https://") {
		log.Error("❌ Unsupported remote URL format: %s", RedactURLCredentials(remoteURL))
		return "", fmt.Errorf("unsupported remote URL format: %s", RedactURLCredentials(remoteURL))
	}

	// Remove https:// prefix
	repoIdentifier := strings.TrimPrefix(remoteURL, "https://")

	// Strip x-access-token authentication if present (e.g., "x-access-token:ghs_...@github.com/owner/repo")
	if strings.Contains(repoIdentifier, "@") {
		parts := strings.Split(repoIdentifier, "@")
		if len(parts) >= 2 {
			// Take everything after the last @ symbol (handles multiple @ symbols)
			repoIdentifier = parts[len(parts)-1]
		}
	}

	log.Info("✅ Repository identifier: %s", repoIdentifier)
	log.Info("📋 Completed successfully - got repository identifier")
	return repoIdentifier, nil
}

func (g *GitClient) GetPRDescription(branchName string) (string, error) {
	log.Info("📋 Starting to get PR description for branch: %s", branchName)

	cmd := newRepoCommand("gh", "pr", "view", branchName, "--json", "body", "--jq", ".body")
	g.setWorkDir(cmd)
	output, err := g.executeWithRetry(cmd, "get PR description")

	if err != nil {
		log.Error("❌ Failed to get PR description for branch %s: %v\nOutput: %s", branchName, err, string(output))
		return "", fmt.Errorf("failed to get PR description: %w\nOutput: %s", err, string(output))
	}

	description := strings.TrimSpace(string(output))
	log.Info("✅ Successfully got PR description")
	log.Info("📋 Completed successfully - got PR description")
	return description, nil
}

func (g *GitClient) UpdatePRDescription(branchName, newDescription string) error {
	log.Info("📋 Starting to update PR description for branch: %s", branchName)

	cmd := newRepoCommand("gh", "pr", "edit", branchName, "--body", newDescription)
	g.setWorkDir(cmd)
	output, err := g.executeWithRetry(cmd, "update PR description")

	if err != nil {
		log.Error("❌ Failed to update PR description for branch %s: %v\nOutput: %s", branchName, err, string(output))
		return fmt.Errorf("failed to update PR description: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully updated PR description")
	log.Info("📋 Completed successfully - updated PR description")
	return nil
}

func (g *GitClient) GetPRTitle(branchName string) (string, error) {
	log.Info("📋 Starting to get PR title for branch: %s", branchName)

	cmd := newRepoCommand("gh", "pr", "view", branchName, "--json", "title", "--jq", ".title")
	g.setWorkDir(cmd)
	output, err := g.executeWithRetry(cmd, "get PR title")

	if err != nil {
		log.Error("❌ Failed to get PR title for branch %s: %v\nOutput: %s", branchName, err, string(output))
		return "", fmt.Errorf("failed to get PR title: %w\nOutput: %s", err, string(output))
	}

	title := strings.TrimSpace(string(output))
	log.Info("✅ Successfully got PR title: %s", title)
	log.Info("📋 Completed successfully - got PR title")
	return title, nil
}

func (g *GitClient) UpdatePRTitle(branchName, newTitle string) error {
	log.Info("📋 Starting to update PR title for branch: %s", branchName)

	// Get current description first in case we need to prepend overflow
	currentDescription, err := g.GetPRDescription(branchName)
	if err != nil {
		log.Warn("⚠️ Failed to get current PR description, continuing with title update only: %v", err)
		currentDescription = ""
	}

	// Validate and truncate PR title if necessary
	validationResult := ValidateAndTruncatePRTitle(newTitle, currentDescription)

	// If title was truncated, prepend overflow to description
	if validationResult.DescriptionPrefix != "" {
		log.Warn("⚠️ PR title exceeded %d characters, truncating to '%s' and moving overflow to description",
			MaxGitHubPRTitleLength, validationResult.Title)

		newDescription := validationResult.DescriptionPrefix + currentDescription

		// Update both title and description
		if err := g.UpdatePRDescription(branchName, newDescription); err != nil {
			log.Error("❌ Failed to update PR description with overflow text: %v", err)
			return fmt.Errorf("failed to update PR description with overflow: %w", err)
		}
	}

	// Update the title
	cmd := newRepoCommand("gh", "pr", "edit", branchName, "--title", validationResult.Title)
	g.setWorkDir(cmd)
	output, err := g.executeWithRetry(cmd, "update PR title")

	if err != nil {
		log.Error("❌ Failed to update PR title for branch %s: %v\nOutput: %s", branchName, err, string(output))
		return fmt.Errorf("failed to update PR title: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully updated PR title")
	log.Info("📋 Completed successfully - updated PR title")
	return nil
}

func (g *GitClient) GetPRState(branchName string) (string, error) {
	log.Info("📋 Starting to get PR state for branch: %s", branchName)

	cmd := newRepoCommand("gh", "pr", "view", branchName, "--json", "state", "--jq", ".state")
	g.setWorkDir(cmd)
	output, err := g.executeWithRetry(cmd, "get PR state")

	if err != nil {
		log.Error("❌ Failed to get PR state for branch %s: %v\nOutput: %s", branchName, err, string(output))
		return "", fmt.Errorf("failed to get PR state: %w\nOutput: %s", err, string(output))
	}

	state := strings.TrimSpace(string(output))
	log.Info("✅ Retrieved PR state: %s", state)
	log.Info("📋 Completed successfully - got PR state")
	return strings.ToLower(state), nil
}

func (g *GitClient) ExtractPRIDFromURL(prURL string) string {
	if prURL == "" {
		return ""
	}

	// Extract PR number from URL like https://github.com/user/repo/pull/1234
	parts := strings.Split(prURL, "/")
	if len(parts) > 0 && parts[len(parts)-1] != "" {
		return parts[len(parts)-1]
	}

	return ""
}

func (g *GitClient) GetPRStateByID(prID string) (string, error) {
	log.Info("📋 Starting to get PR state by ID: %s", prID)

	cmd := newRepoCommand("gh", "pr", "view", prID, "--json", "state", "--jq", ".state")
	g.setWorkDir(cmd)
	output, err := g.executeWithRetry(cmd, "get PR state by ID")

	if err != nil {
		log.Error("❌ Failed to get PR state for PR ID %s: %v\nOutput: %s", prID, err, string(output))
		return "", fmt.Errorf("failed to get PR state by ID: %w\nOutput: %s", err, string(output))
	}

	state := strings.TrimSpace(string(output))
	log.Info("✅ Retrieved PR state by ID: %s", state)
	log.Info("📋 Completed successfully - got PR state by ID")
	return strings.ToLower(state), nil
}

// parsePRMergedBy extracts the display name of the user who merged a PR from
// the JSON output of `gh pr view --json mergedBy`. It prefers the full name,
// falls back to the GitHub login, and returns an empty string when the merger
// cannot be determined (e.g. the PR isn't merged, so mergedBy is null).
func parsePRMergedBy(jsonOutput []byte) string {
	var parsed struct {
		MergedBy *struct {
			Login string `json:"login"`
			Name  string `json:"name"`
		} `json:"mergedBy"`
	}
	if err := json.Unmarshal(jsonOutput, &parsed); err != nil || parsed.MergedBy == nil {
		return ""
	}
	if name := strings.TrimSpace(parsed.MergedBy.Name); name != "" {
		return name
	}
	return strings.TrimSpace(parsed.MergedBy.Login)
}

// GetPRMergedBy returns the display name of the user who merged the PR for the
// given branch. Returns an empty string when the merger is unknown.
func (g *GitClient) GetPRMergedBy(branchName string) (string, error) {
	log.Info("📋 Starting to get PR merger for branch: %s", branchName)

	cmd := newRepoCommand("gh", "pr", "view", branchName, "--json", "mergedBy")
	g.setWorkDir(cmd)
	output, err := g.executeWithRetry(cmd, "get PR merger")

	if err != nil {
		log.Error("❌ Failed to get PR merger for branch %s: %v\nOutput: %s", branchName, err, string(output))
		return "", fmt.Errorf("failed to get PR merger: %w\nOutput: %s", err, string(output))
	}

	merger := parsePRMergedBy(output)
	log.Info("✅ Retrieved PR merger: %q", merger)
	log.Info("📋 Completed successfully - got PR merger")
	return merger, nil
}

// GetPRMergedByID returns the display name of the user who merged the PR with
// the given ID. Returns an empty string when the merger is unknown.
func (g *GitClient) GetPRMergedByID(prID string) (string, error) {
	log.Info("📋 Starting to get PR merger by ID: %s", prID)

	cmd := newRepoCommand("gh", "pr", "view", prID, "--json", "mergedBy")
	g.setWorkDir(cmd)
	output, err := g.executeWithRetry(cmd, "get PR merger by ID")

	if err != nil {
		log.Error("❌ Failed to get PR merger for PR ID %s: %v\nOutput: %s", prID, err, string(output))
		return "", fmt.Errorf("failed to get PR merger by ID: %w\nOutput: %s", err, string(output))
	}

	merger := parsePRMergedBy(output)
	log.Info("✅ Retrieved PR merger by ID: %q", merger)
	log.Info("📋 Completed successfully - got PR merger by ID")
	return merger, nil
}

func (g *GitClient) GetLocalBranches() ([]string, error) {
	log.Info("📋 Starting to get local branches")

	cmd := newRepoCommand("git", "branch", "--format=%(refname:short)")
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to get local branches: %v\nOutput: %s", err, string(output))
		return nil, fmt.Errorf("failed to get local branches: %w\nOutput: %s", err, string(output))
	}

	branchList := strings.TrimSpace(string(output))
	if branchList == "" {
		log.Info("✅ No local branches found")
		log.Info("📋 Completed successfully - got local branches")
		return []string{}, nil
	}

	branches := strings.Split(branchList, "\n")
	var cleanBranches []string
	for _, branch := range branches {
		cleanBranch := strings.TrimSpace(branch)
		if cleanBranch != "" {
			cleanBranches = append(cleanBranches, cleanBranch)
		}
	}

	log.Info("✅ Found %d local branches", len(cleanBranches))
	log.Info("📋 Completed successfully - got local branches")
	return cleanBranches, nil
}

func (g *GitClient) RemoteBranchExists(branchName string) (bool, error) {
	log.Info("📋 Starting to check if remote branch exists: %s", branchName)

	// Use git ls-remote to check if the branch exists on the remote
	// This checks origin/branchName without fetching
	cmd := newRepoCommand("git", "ls-remote", "--heads", "origin", branchName)
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to check remote branch %s: %v\nOutput: %s", branchName, err, string(output))
		return false, fmt.Errorf("failed to check remote branch %s: %w\nOutput: %s", branchName, err, string(output))
	}

	// If output is empty, the branch doesn't exist on remote
	exists := strings.TrimSpace(string(output)) != ""

	if exists {
		log.Info("✅ Remote branch %s exists", branchName)
	} else {
		log.Info("ℹ️ Remote branch %s does not exist", branchName)
	}

	log.Info("📋 Completed successfully - checked remote branch existence")
	return exists, nil
}

func (g *GitClient) CheckoutRemoteBranch(branchName string) error {
	log.Info("📋 Starting to checkout remote branch: %s", branchName)

	// First, fetch the branch from remote
	fetchCmd := newRepoCommand("git", "fetch", "origin", branchName)
	g.setWorkDir(fetchCmd)
	fetchOutput, fetchErr := fetchCmd.CombinedOutput()

	if fetchErr != nil {
		log.Error("❌ Git fetch failed for branch %s: %v\nOutput: %s", branchName, fetchErr, string(fetchOutput))
		return fmt.Errorf("git fetch failed: %w\nOutput: %s", fetchErr, string(fetchOutput))
	}

	log.Info("✅ Successfully fetched remote branch: %s", branchName)

	// Now checkout the branch, creating a local tracking branch
	checkoutCmd := newRepoCommand("git", "checkout", "-b", branchName, fmt.Sprintf("origin/%s", branchName))
	g.setWorkDir(checkoutCmd)
	checkoutOutput, checkoutErr := checkoutCmd.CombinedOutput()

	if checkoutErr != nil {
		log.Error("❌ Git checkout failed for remote branch %s: %v\nOutput: %s", branchName, checkoutErr, string(checkoutOutput))
		return fmt.Errorf("git checkout failed: %w\nOutput: %s", checkoutErr, string(checkoutOutput))
	}

	log.Info("✅ Successfully checked out remote branch: %s", branchName)
	log.Info("📋 Completed successfully - checked out remote branch")
	return nil
}

// DeleteLocalBranch deletes a branch, but never one with commits that are not on GitHub.
func (g *GitClient) DeleteLocalBranch(branchName string) error {
	log.Info("📋 Starting to delete local branch: %s", branchName)
	if g.BranchHasCommitsNotOnOrigin(branchName) {
		if _, told := keptBranchesLogged.LoadOrStore(branchName, true); !told {
			log.Warn("⚠️ Keeping branch %s: it has commits that are not on GitHub", branchName)
		}
		return fmt.Errorf("kept branch %s: %w", branchName, ErrBranchNotOnGitHub)
	}

	cmd := newRepoCommand("git", "branch", "-D", branchName)
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to delete local branch %s: %v\nOutput: %s", branchName, err, string(output))
		return fmt.Errorf("failed to delete local branch %s: %w\nOutput: %s", branchName, err, string(output))
	}

	log.Info("✅ Successfully deleted local branch: %s", branchName)
	log.Info("📋 Completed successfully - deleted local branch")
	return nil
}

func (g *GitClient) ValidateRemoteAccess() error {
	log.Info("📋 Starting to validate remote repository access")

	// Get raw remote URL for error messages (without conversion)
	rawRemoteURL, err := g.getRawRemoteURL()
	if err != nil {
		log.Error("❌ Failed to get remote URL: %v", err)
		return fmt.Errorf("failed to get remote URL: %w", err)
	}

	log.Info("🔍 Testing remote access for: %s", RedactURLCredentials(rawRemoteURL))

	// Test remote access with git ls-remote HEAD with 10s timeout
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Set environment variables to prevent credential prompting
	cmd := newRepoCommandContext(ctx, []string{
		"GIT_TERMINAL_PROMPT=0",
		"SSH_ASKPASS=",
		"DISPLAY=", // Disable X11 forwarding for SSH
		"GIT_SSH_COMMAND=ssh -o BatchMode=yes -o ConnectTimeout=10", // Force non-interactive SSH
	}, "git", "ls-remote", "origin", "HEAD")
	g.setWorkDir(cmd)
	// sudo can't pass a SIGKILL on, so the timeout kills the whole group, as for fetch.
	configureFetchProcessGroup(cmd, FetchOriginWaitDelay)

	output, err := cmd.CombinedOutput()
	if err != nil {
		log.Error("❌ Remote access validation failed: %v\nOutput: %s", err, string(output))
		return g.parseRemoteAccessError(err, string(output), rawRemoteURL)
	}

	log.Info("✅ Remote repository access validated successfully")
	log.Info("📋 Completed successfully - validated remote repository access")
	return nil
}

func (g *GitClient) parseRemoteAccessError(err error, output, remoteURL string) error {
	remoteURL = RedactURLCredentials(remoteURL)
	outputStr := strings.ToLower(output)

	// Check for timeout first
	if strings.Contains(err.Error(), "context deadline exceeded") {
		return fmt.Errorf(
			"remote repository access timed out after 10 seconds for %s. Check your network connection",
			remoteURL,
		)
	}

	// SSH credential issues
	if strings.Contains(outputStr, "permission denied (publickey)") {
		return fmt.Errorf(
			"SSH key authentication failed for %s. Please ensure your SSH key is added to your Git provider and loaded in ssh-agent (or use a key without passphrase)",
			remoteURL,
		)
	}

	// SSH passphrase/key loading issues
	if strings.Contains(outputStr, "enter passphrase") || strings.Contains(outputStr, "bad passphrase") {
		return fmt.Errorf(
			"SSH key requires passphrase for %s. Please add your key to ssh-agent with 'ssh-add ~/.ssh/id_rsa' or use a key without passphrase",
			remoteURL,
		)
	}

	if strings.Contains(outputStr, "could not read from remote repository") {
		return fmt.Errorf("cannot access remote repository %s. Check your SSH keys or network connection", remoteURL)
	}

	if strings.Contains(outputStr, "host key verification failed") {
		return fmt.Errorf(
			"SSH host key verification failed for %s. Run 'ssh-keyscan' to add the host key or disable StrictHostKeyChecking",
			remoteURL,
		)
	}

	// HTTPS credential issues
	if strings.Contains(outputStr, "authentication failed") {
		return fmt.Errorf("HTTPS authentication failed for %s. Please check credentials or use SSH", remoteURL)
	}

	if strings.Contains(outputStr, "repository not found") {
		return fmt.Errorf("repository not found: %s. Check the URL and your access permissions", remoteURL)
	}

	// Network/connectivity issues
	if strings.Contains(outputStr, "could not resolve host") {
		return fmt.Errorf("network error: cannot resolve host for %s", remoteURL)
	}

	if strings.Contains(outputStr, "connection timed out") || strings.Contains(outputStr, "network is unreachable") {
		return fmt.Errorf("network connection failed for %s. Check your internet connection", remoteURL)
	}

	// Generic fallback
	return fmt.Errorf("remote repository access failed for %s: %w\nOutput: %s", remoteURL, err, output)
}

type RemoteRepoDetails struct {
	Owner string
	Repo  string
}

func (g *GitClient) extractRemoteRepoDetails(remoteURL string) (*RemoteRepoDetails, error) {
	if strings.HasPrefix(remoteURL, "git@github.com:") {
		// SSH format: git@github.com:owner/repo.git
		parts := strings.TrimPrefix(remoteURL, "git@github.com:")
		parts = strings.TrimSuffix(parts, ".git")
		pathParts := strings.Split(parts, "/")
		if len(pathParts) != 2 {
			return nil, fmt.Errorf("invalid SSH URL format: %s", remoteURL)
		}
		return &RemoteRepoDetails{
			Owner: pathParts[0],
			Repo:  pathParts[1],
		}, nil
	} else if strings.Contains(remoteURL, "github.com") {
		// HTTPS format: https://github.com/owner/repo.git or https://x-access-token:TOKEN@github.com/owner/repo.git
		// Extract the path part after github.com
		var pathPart string
		if strings.Contains(remoteURL, "@github.com") {
			// Already has token format
			parts := strings.Split(remoteURL, "@github.com")
			if len(parts) != 2 {
				return nil, fmt.Errorf("invalid HTTPS URL format: %s", remoteURL)
			}
			pathPart = parts[1]
		} else {
			// Standard HTTPS format
			parts := strings.Split(remoteURL, "github.com")
			if len(parts) != 2 {
				return nil, fmt.Errorf("invalid HTTPS URL format: %s", remoteURL)
			}
			pathPart = parts[1]
		}

		// Remove leading slash and .git suffix
		pathPart = strings.TrimPrefix(pathPart, "/")
		pathPart = strings.TrimSuffix(pathPart, ".git")

		pathParts := strings.Split(pathPart, "/")
		if len(pathParts) != 2 {
			return nil, fmt.Errorf("invalid HTTPS URL path: %s", pathPart)
		}
		return &RemoteRepoDetails{
			Owner: pathParts[0],
			Repo:  pathParts[1],
		}, nil
	}

	// Not a GitHub repository
	return nil, nil
}

func (g *GitClient) UpdateRemoteURLWithToken(token string) error {
	log.Info("📋 Starting to update remote URL with GitHub token")

	// Get current remote URL
	cmd := newRepoCommand("git", "remote", "get-url", "origin")
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()
	if err != nil {
		log.Error("❌ Failed to get current remote URL: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("failed to get current remote URL: %w\nOutput: %s", err, string(output))
	}

	currentURL := strings.TrimSpace(string(output))
	log.Info("🔍 Current remote URL: %s", RedactURLCredentials(currentURL))

	// Extract repository details
	repoDetails, err := g.extractRemoteRepoDetails(currentURL)
	if err != nil {
		log.Error("❌ Failed to parse remote URL: %v", err)
		return fmt.Errorf("failed to parse remote URL: %w", err)
	}

	if repoDetails == nil {
		log.Info("⚠️ Not a GitHub repository, skipping token update: %s", RedactURLCredentials(currentURL))
		return nil
	}

	// Construct new URL with token
	newURL := fmt.Sprintf("https://x-access-token:%s@github.com/%s/%s.git", token, repoDetails.Owner, repoDetails.Repo)

	// Update the remote URL
	cmd = newRepoCommand("git", "remote", "set-url", "origin", newURL)
	g.setWorkDir(cmd)
	output, err = cmd.CombinedOutput()
	if err != nil {
		log.Error("❌ Failed to update remote URL: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("failed to update remote URL: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully updated remote URL with GitHub token for %s/%s", repoDetails.Owner, repoDetails.Repo)
	log.Info("📋 Completed successfully - updated remote URL with token")
	return nil
}

// FetchOriginTimeout bounds every git fetch. A var, not a const, so tests can shorten it.
var FetchOriginTimeout = 5 * time.Minute

// FetchOriginWaitDelay bounds how long a killed fetch's descendants (e.g. a stuck
// git-remote-https) can hold the output pipes open. A var so tests can shorten it.
var FetchOriginWaitDelay = 5 * time.Second

// FetchOrigin prunes deleted origin refs so a reused nested branch name doesn't conflict
// with a stale parent ref. Safe for concurrent calls; it only updates tracking refs.
func (g *GitClient) FetchOrigin() error {
	log.Info("📋 Starting to fetch from origin")
	ctx, cancel := context.WithTimeout(context.Background(), FetchOriginTimeout)
	defer cancel()
	cmd := newRepoCommandContext(ctx, nil, "git", "fetch", "--prune", "origin")
	g.setWorkDir(cmd)
	configureFetchProcessGroup(cmd, FetchOriginWaitDelay)
	output, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			log.Error("❌ Git fetch timed out after %s\nOutput: %s", FetchOriginTimeout, string(output))
			return fmt.Errorf("git fetch timed out after %s: %w\nOutput: %s", FetchOriginTimeout, err, string(output))
		}
		log.Error("❌ Git fetch failed: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("git fetch failed: %w\nOutput: %s", err, string(output))
	}
	log.Info("✅ Successfully fetched from origin")
	return nil
}

// FindPRTemplate searches for GitHub PR template in standard locations
// Returns the template content if found, empty string otherwise
func (g *GitClient) FindPRTemplate() (string, error) {
	log.Info("🔍 Searching for GitHub PR template")

	// Standard locations per GitHub docs
	// https://docs.github.com/en/communities/using-templates-to-encourage-useful-issues-and-pull-requests/creating-a-pull-request-template-for-your-repository
	templatePaths := []string{
		"pull_request_template.md",
		"PULL_REQUEST_TEMPLATE.md",
		".github/pull_request_template.md",
		".github/PULL_REQUEST_TEMPLATE.md",
		"docs/pull_request_template.md",
		"docs/PULL_REQUEST_TEMPLATE.md",
		".github/PULL_REQUEST_TEMPLATE/pull_request_template.md",
	}

	for _, path := range templatePaths {
		if content, err := readRepoFile("", path); err == nil {
			log.Info("✅ Found PR template at: %s", path)
			return strings.TrimSpace(string(content)), nil
		}
	}

	log.Info("ℹ️ No PR template found in standard locations")
	return "", nil
}

// =============================================================================
// Worktree Operations
// =============================================================================

// CreateWorktree creates a new worktree at the specified path for the given branch.
// If baseRef is provided (e.g., "origin/main"), the branch is created from that ref.
// If baseRef is empty, the branch is created from the current HEAD.
// The branch follows no other branch, so a plain git push in it never suggests baseRef.
func (g *GitClient) CreateWorktree(worktreePath, branchName, baseRef string) error {
	log.Info("📋 Starting to create worktree at %s for branch %s (baseRef: %s)", worktreePath, branchName, baseRef)

	// git worktree add <path> -b <branch> [<baseRef>] creates worktree with a new branch
	var cmd *exec.Cmd
	if baseRef != "" {
		cmd = newRepoCommand("git", "worktree", "add", "--no-track", worktreePath, "-b", branchName, baseRef)
	} else {
		cmd = newRepoCommand("git", "worktree", "add", "--no-track", worktreePath, "-b", branchName)
	}
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to create worktree: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("failed to create worktree: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully created worktree at %s for branch %s", worktreePath, branchName)
	return nil
}

// CreateBranch creates a local branch at baseRef without checking it out.
// Like CreateWorktree, the branch follows no other branch.
func (g *GitClient) CreateBranch(branchName, baseRef string) error {
	log.Info("📋 Starting to create branch %s at %s", branchName, baseRef)

	cmd := newRepoCommand("git", "branch", "--no-track", branchName, baseRef)
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to create branch %s: %v\nOutput: %s", branchName, err, string(output))
		return fmt.Errorf("failed to create branch %s: %w\nOutput: %s", branchName, err, string(output))
	}

	log.Info("✅ Successfully created branch %s at %s", branchName, baseRef)
	return nil
}

// AddWorktreeForBranch creates a worktree at the specified path that checks out an existing branch.
// It creates no branch, so unlike CreateWorktree it never writes .git/config.
func (g *GitClient) AddWorktreeForBranch(worktreePath, branchName string) error {
	log.Info("📋 Starting to create worktree at %s for existing branch %s", worktreePath, branchName)

	cmd := newRepoCommand("git", "worktree", "add", worktreePath, branchName)
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to create worktree: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("failed to create worktree: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully created worktree at %s for branch %s", worktreePath, branchName)
	return nil
}

// RemoveWorktree removes a worktree at the specified path.
// The --force flag is used to remove even if there are uncommitted changes.
func (g *GitClient) RemoveWorktree(worktreePath string) error {
	log.Info("📋 Starting to remove worktree at %s", worktreePath)

	cmd := newRepoCommand("git", "worktree", "remove", worktreePath, "--force")
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to remove worktree: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("failed to remove worktree: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully removed worktree at %s", worktreePath)
	return nil
}

// ListWorktrees returns a list of all worktrees for the repository
func (g *GitClient) ListWorktrees() ([]WorktreeInfo, error) {
	log.Info("📋 Starting to list worktrees")

	cmd := newRepoCommand("git", "worktree", "list", "--porcelain")
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to list worktrees: %v\nOutput: %s", err, string(output))
		return nil, fmt.Errorf("failed to list worktrees: %w\nOutput: %s", err, string(output))
	}

	// Parse porcelain output format:
	// worktree /path/to/worktree
	// HEAD <commit>
	// branch refs/heads/<branch>
	// (empty line)
	var worktrees []WorktreeInfo
	var current WorktreeInfo

	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			if current.Path != "" {
				worktrees = append(worktrees, current)
				current = WorktreeInfo{}
			}
			continue
		}

		if strings.HasPrefix(line, "worktree ") {
			current.Path = strings.TrimPrefix(line, "worktree ")
		} else if strings.HasPrefix(line, "HEAD ") {
			current.Commit = strings.TrimPrefix(line, "HEAD ")
		} else if strings.HasPrefix(line, "branch ") {
			// Convert refs/heads/branch to just branch
			ref := strings.TrimPrefix(line, "branch ")
			current.Branch = strings.TrimPrefix(ref, "refs/heads/")
		}
	}

	// Don't forget the last worktree if output doesn't end with empty line
	if current.Path != "" {
		worktrees = append(worktrees, current)
	}

	log.Info("✅ Found %d worktrees", len(worktrees))
	return worktrees, nil
}

// WorktreeExists checks if a worktree exists at the given path
func (g *GitClient) WorktreeExists(worktreePath string) bool {
	worktrees, err := g.ListWorktrees()
	if err != nil {
		return false
	}

	// Resolve symlinks in the input path for accurate comparison.
	// On macOS, /var is a symlink to /private/var, so git stores paths
	// with resolved symlinks while callers may pass unresolved paths.
	normalizedInput, err := filepath.EvalSymlinks(worktreePath)
	if err != nil {
		// If path doesn't exist or can't be resolved, use original
		normalizedInput = worktreePath
	}

	for _, wt := range worktrees {
		if wt.Path == normalizedInput {
			return true
		}
	}

	return false
}

// PruneWorktrees removes administrative files for worktrees that no longer exist on disk
func (g *GitClient) PruneWorktrees() error {
	log.Info("📋 Starting to prune stale worktree entries")

	cmd := newRepoCommand("git", "worktree", "prune")
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to prune worktrees: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("failed to prune worktrees: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully pruned stale worktree entries")
	return nil
}

// =============================================================================
// Worktree-Specific Git Operations
// =============================================================================

// ResetHardInWorktree performs a git reset --hard HEAD in the specified worktree
func (g *GitClient) ResetHardInWorktree(worktreePath string) error {
	log.Info("📋 Starting to reset hard in worktree: %s", worktreePath)

	// Check if worktree has any commits first
	hasCommits, err := g.hasCommitsInDir(worktreePath)
	if err != nil {
		log.Error("❌ Failed to check if worktree has commits: %v", err)
		return fmt.Errorf("failed to check if worktree has commits: %w", err)
	}

	if !hasCommits {
		log.Info("ℹ️ Worktree has no commits yet - skipping reset")
		return nil
	}

	cmd := newRepoCommand("git", "reset", "--hard", "HEAD")
	cmd.Dir = worktreePath
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Git reset hard failed in worktree: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("git reset hard failed in worktree: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully reset hard in worktree: %s", worktreePath)
	return nil
}

// hasCommitsInDir checks if the repository at the given directory has any commits
func (g *GitClient) hasCommitsInDir(dir string) (bool, error) {
	cmd := newRepoCommand("git", "rev-parse", "--verify", "HEAD")
	cmd.Dir = dir
	err := cmd.Run()
	return err == nil, nil
}

// CleanUntrackedInWorktree removes untracked files in the specified worktree
func (g *GitClient) CleanUntrackedInWorktree(worktreePath string) error {
	log.Info("📋 Starting to clean untracked files in worktree: %s", worktreePath)

	cmd := newRepoCommand("git", "clean", "-fd")
	cmd.Dir = worktreePath
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Git clean failed in worktree: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("git clean failed in worktree: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully cleaned untracked files in worktree: %s", worktreePath)
	return nil
}

// PullLatestInWorktree pulls latest changes in the specified worktree
func (g *GitClient) PullLatestInWorktree(worktreePath string) error {
	log.Info("📋 Starting to pull latest changes in worktree: %s", worktreePath)

	args, err := pullArgs(worktreePath)
	if err != nil {
		return err
	}
	cmd := newRepoCommand("git", args...)
	cmd.Dir = worktreePath
	output, err := cmd.CombinedOutput()

	if err != nil {
		outputStr := strings.ToLower(string(output))

		// Check if error is due to no upstream branch configured
		if strings.Contains(outputStr, "no tracking information") ||
			strings.Contains(outputStr, "no upstream branch") ||
			strings.Contains(outputStr, "there is no tracking information for the current branch") {
			log.Info("ℹ️ No remote branch exists yet in worktree - nothing to pull")
			return nil
		}

		// Check if error is due to remote branch being deleted
		if strings.Contains(outputStr, "no such ref was fetched") ||
			strings.Contains(outputStr, "couldn't find remote ref") {
			// Check if branch was ever pushed (has upstream tracking)
			hasPushed, trackErr := g.HasUpstreamTrackingInWorktree(worktreePath)
			if trackErr != nil {
				log.Warn("⚠️ Failed to check upstream tracking in worktree: %v", trackErr)
			}

			if !hasPushed {
				// Branch was never pushed - this is not an error, just nothing to pull
				log.Info("ℹ️ Branch in worktree has no upstream - never pushed, nothing to pull")
				return nil
			}

			// Branch was pushed but now deleted on remote
			log.Warn("⚠️ Remote branch has been deleted for worktree")
			return fmt.Errorf("remote branch deleted: %w", err)
		}

		if conflictErr := undoStoppedRebase(worktreePath, output); conflictErr != nil {
			return conflictErr
		}

		log.Error("❌ Git pull failed in worktree: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("git pull failed in worktree: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully pulled latest changes in worktree: %s", worktreePath)
	return nil
}

// AddAllInWorktree adds all changes in the specified worktree
func (g *GitClient) AddAllInWorktree(worktreePath string) error {
	log.Info("📋 Starting to add all changes in worktree: %s", worktreePath)

	cmd := newRepoCommand("git", "add", ".")
	cmd.Dir = worktreePath
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Git add failed in worktree: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("git add failed in worktree: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully added all changes in worktree: %s", worktreePath)
	return nil
}

// CommitInWorktree commits changes in the specified worktree
func (g *GitClient) CommitInWorktree(worktreePath, message string) error {
	log.Info("📋 Starting to commit in worktree: %s", worktreePath)

	cmd := newRepoCommand("git", "commit", "-m", message)
	cmd.Dir = worktreePath
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Git commit failed in worktree: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("git commit failed in worktree: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully committed changes in worktree: %s", worktreePath)
	return nil
}

// PushBranchFromWorktree pushes a branch from the specified worktree, as PushBranch does. target,
// when not nil, is what LearnPushTarget said for this folder after the coding tool last ran.
func (g *GitClient) PushBranchFromWorktree(worktreePath, branchName, jobBranch string, target *PushTarget) error {
	return g.PushBranchFromWorktreeWithin(context.Background(), worktreePath, branchName, jobBranch, target)
}

// PushBranchFromWorktreeWithin is PushBranchFromWorktree whose push is stopped once ctx ends.
func (g *GitClient) PushBranchFromWorktreeWithin(ctx context.Context, worktreePath, branchName, jobBranch string, target *PushTarget) error {
	log.Info("📋 Starting to push branch %s from worktree: %s", branchName, worktreePath)

	output, err := g.pushBranch(ctx, worktreePath, branchName, jobBranch, target)

	if err != nil {
		log.Error("❌ Git push failed in worktree: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("git push failed in worktree: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully pushed branch %s from worktree: %s", branchName, worktreePath)
	return nil
}

// ErrNotPushable is returned instead of pushing a branch nairid must not push.
var ErrNotPushable = errors.New("nairid pushes only the branch it names, and never the default branch")

// RemoteHeadTimeout bounds asking the remote for its default branch. A var so tests can shorten it.
var RemoteHeadTimeout = 10 * time.Second

// pushBranch is the only place nairid pushes. It checks the branch against the default branch
// (learning it unless given target), and the refspec names both ends and has no "+", so no push
// setting or upstream in the clone can change which branch is updated, and nothing is forced. Tags
// and push options the clone's config adds are not sent. Once ctx ends the push is stopped.
func (g *GitClient) pushBranch(ctx context.Context, dir, branchName, jobBranch string, target *PushTarget) ([]byte, error) {
	if target == nil {
		target = g.LearnPushTarget(dir)
	}
	if err := target.Allows(dir, branchName, jobBranch); err != nil {
		log.Error("🛑 Not pushing: %v", err)
		return nil, err
	}
	ref := "refs/heads/" + branchName
	cmd := newRepoCommandContext(ctx, nil, "git", "-c", "push.pushOption=", "push", "-u", "--no-follow-tags", "--no-recurse-submodules", "--", "origin", ref+":"+ref)
	cmd.Dir = dir
	if ctx.Done() != nil {
		// sudo can't pass a SIGKILL on, so the end of ctx kills the whole group, as for fetch.
		configureFetchProcessGroup(cmd, FetchOriginWaitDelay)
	}
	return cmd.CombinedOutput()
}

// PushTarget is what nairid learned about origin right before a push from a folder.
type PushTarget struct {
	defaultBranch string // "" when it could not be checked
}

// LearnPushTarget asks origin, by name, for its default branch. The answer counts only when a push
// to origin goes to the one URL that is asked; otherwise the default could not be checked.
func (g *GitClient) LearnPushTarget(dir string) *PushTarget {
	target := &PushTarget{}
	askedURL, askedErr := repoGitOutput(dir, "remote", "get-url", "--all", "origin")
	pushURL, pushErr := repoGitOutput(dir, "remote", "get-url", "--push", "--all", "origin")
	if askedErr != nil || pushErr != nil || pushURL == "" || pushURL != askedURL || strings.Contains(pushURL, "\n") {
		log.Warn("⚠️ The default branch could not be checked: a push to origin does not go to exactly the one URL that is asked")
		return target
	}
	name, err := remoteDefaultBranch(dir)
	if err != nil {
		log.Warn("⚠️ The default branch could not be checked: %v", err)
		return target
	}
	target.defaultBranch = name
	return target
}

// Allows returns ErrNotPushable unless branch is a plain branch name and not the default branch,
// in any letter case. When the default could not be checked (also for a nil target), only
// jobBranch, the branch nairid made for the job, may be pushed.
// DefaultBranch is origin's default branch, "" when it could not be checked.
func (t *PushTarget) DefaultBranch() string {
	if t == nil {
		return ""
	}
	return t.defaultBranch
}

func (t *PushTarget) Allows(dir, branch, jobBranch string) error {
	if !plainBranchName(dir, branch) {
		return fmt.Errorf("%w: %q is not a plain branch name", ErrNotPushable, branch)
	}
	if t == nil || t.defaultBranch == "" {
		if branch == jobBranch && IsJobBranchName(branch) {
			return nil
		}
		return fmt.Errorf("%w: the default branch could not be checked, and %q is not the branch nairid made for this job", ErrNotPushable, branch)
	}
	if strings.EqualFold(branch, t.defaultBranch) {
		return fmt.Errorf("%w: %q is the default branch", ErrNotPushable, branch)
	}
	return nil
}

// jobBranchPattern matches the names generateRandomBranchName (usecases) gives job branches.
var jobBranchPattern = regexp.MustCompile(`^nairid/[a-z0-9-]+-[0-9]{8}-[0-9]{6}$`)

// IsJobBranchName reports whether name has the form of the branches nairid makes for jobs.
func IsJobBranchName(name string) bool {
	return jobBranchPattern.MatchString(name)
}

func plainBranchName(dir, branch string) bool {
	if !plainName(branch) || strings.Trim(branch, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._/-") != "" {
		return false
	}
	out, err := repoGitOutput(dir, "check-ref-format", "--branch", branch)
	return err == nil && out == branch
}

func plainName(name string) bool {
	return name != "" && !strings.HasPrefix(name, "+") && !strings.HasPrefix(name, "-") &&
		!strings.ContainsAny(name, ":*") &&
		strings.IndexFunc(name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}

// remoteDefaultBranch asks origin for its default branch.
func remoteDefaultBranch(dir string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), RemoteHeadTimeout)
	defer cancel()
	cmd := newRepoCommandContext(ctx, nil, "git", "ls-remote", "--symref", "--", "origin", "HEAD")
	cmd.Dir = dir
	configureFetchProcessGroup(cmd, FetchOriginWaitDelay)
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return "", fmt.Errorf("no answer within %s", RemoteHeadTimeout)
	}
	if err != nil {
		return "", fmt.Errorf("git ls-remote failed: %w", err)
	}
	return parseRemoteHead(string(output))
}

// parseRemoteHead reads the default branch from ls-remote's stdout. Only exactly one
// "ref: refs/heads/<name>\tHEAD" line with a plain branch name counts as an answer.
func parseRemoteHead(stdout string) (string, error) {
	var targets []string
	for _, line := range strings.Split(stdout, "\n") {
		if target, ok := strings.CutSuffix(line, "\tHEAD"); ok && strings.HasPrefix(target, "ref: ") {
			targets = append(targets, strings.TrimPrefix(target, "ref: "))
		}
	}
	if len(targets) != 1 {
		return "", errors.New("the remote did not name its default branch")
	}
	name, ok := strings.CutPrefix(targets[0], "refs/heads/")
	if !ok || !plainName(name) {
		return "", errors.New("the remote did not name its default branch")
	}
	return name, nil
}

// stdoutAndAll runs cmd and returns its stdout, the only part read as git's answer, and all it
// printed, for logs and error texts.
func stdoutAndAll(cmd *exec.Cmd) (stdout []byte, all []byte, err error) {
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.Bytes(), slices.Concat(out.Bytes(), errOut.Bytes()), err
}

func repoGitOutput(dir string, args ...string) (string, error) {
	cmd := newRepoCommand("git", args...)
	cmd.Dir = dir
	output, err := cmd.Output()
	return strings.TrimSpace(string(output)), err
}

// CreateAndCheckoutBranchInWorktree makes a branch at HEAD and switches to it; uncommitted changes
// come along. It sets no upstream: the first push does.
func (g *GitClient) CreateAndCheckoutBranchInWorktree(worktreePath, branchName string) error {
	cmd := newRepoCommand("git", "checkout", "--no-track", "-b", branchName)
	cmd.Dir = worktreePath
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git checkout -b failed: %w\nOutput: %s", err, string(output))
	}
	return nil
}

// HasUncommittedChangesInWorktree checks if the specified worktree has uncommitted changes
func (g *GitClient) HasUncommittedChangesInWorktree(worktreePath string) (bool, error) {
	log.Info("📋 Starting to check for uncommitted changes in worktree: %s", worktreePath)

	cmd := newRepoCommand("git", "status", "--porcelain")
	cmd.Dir = worktreePath
	stdout, output, err := stdoutAndAll(cmd)

	if err != nil {
		log.Error("❌ Failed to check git status in worktree: %v\nOutput: %s", err, string(output))
		return false, fmt.Errorf("failed to check git status in worktree: %w\nOutput: %s", err, string(output))
	}

	statusOutput := strings.TrimSpace(string(stdout))
	hasChanges := statusOutput != ""

	if hasChanges {
		log.Info("✅ Found uncommitted changes in worktree")
	} else {
		log.Info("✅ No uncommitted changes found in worktree")
	}

	return hasChanges, nil
}

// GetCurrentBranchInWorktree gets the current branch name in the specified worktree
func (g *GitClient) GetCurrentBranchInWorktree(worktreePath string) (string, error) {
	log.Info("📋 Starting to get current branch in worktree: %s", worktreePath)

	cmd := newRepoCommand("git", "branch", "--show-current")
	cmd.Dir = worktreePath
	stdout, output, err := stdoutAndAll(cmd)

	if err != nil {
		log.Error("❌ Failed to get current branch in worktree: %v\nOutput: %s", err, string(output))
		return "", fmt.Errorf("failed to get current branch in worktree: %w\nOutput: %s", err, string(output))
	}

	branch := strings.TrimSpace(string(stdout))
	if branch == "" {
		log.Error("❌ Worktree is in detached HEAD state")
		return "", fmt.Errorf("worktree is in detached HEAD state")
	}

	log.Info("✅ Current branch in worktree: %s", branch)
	return branch, nil
}

// GetLatestCommitHashInWorktree gets the latest commit hash in the specified worktree
func (g *GitClient) GetLatestCommitHashInWorktree(worktreePath string) (string, error) {
	log.Info("📋 Starting to get latest commit hash in worktree: %s", worktreePath)

	cmd := newRepoCommand("git", "rev-parse", "HEAD")
	cmd.Dir = worktreePath
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to get latest commit hash in worktree: %v\nOutput: %s", err, string(output))
		return "", fmt.Errorf("failed to get latest commit hash in worktree: %w\nOutput: %s", err, string(output))
	}

	commitHash := strings.TrimSpace(string(output))
	log.Info("✅ Latest commit hash in worktree: %s", commitHash)
	return commitHash, nil
}

// GetRemoteURLInWorktree gets the remote URL from the specified worktree
func (g *GitClient) GetRemoteURLInWorktree(worktreePath string) (string, error) {
	log.Info("📋 Starting to get remote URL in worktree: %s", worktreePath)

	cmd := newRepoCommand("git", "remote", "get-url", "origin")
	cmd.Dir = worktreePath
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to get remote URL in worktree: %v\nOutput: %s", err, string(output))
		return "", fmt.Errorf("failed to get remote URL in worktree: %w\nOutput: %s", err, string(output))
	}

	remoteURL := strings.TrimSpace(string(output))

	// Convert SSH URL to HTTPS if needed for GitHub links
	if strings.HasPrefix(remoteURL, "git@github.com:") {
		remoteURL = strings.Replace(remoteURL, "git@github.com:", "https://github.com/", 1)
		remoteURL = strings.TrimSuffix(remoteURL, ".git")
	} else if strings.HasSuffix(remoteURL, ".git") {
		remoteURL = strings.TrimSuffix(remoteURL, ".git")
	}

	log.Info("✅ Remote URL in worktree: %s", RedactURLCredentials(remoteURL))
	return remoteURL, nil
}

// HasExistingPRInWorktree checks if a PR already exists for a branch from the worktree context
func (g *GitClient) HasExistingPRInWorktree(worktreePath, branchName string) (bool, error) {
	log.Info("📋 Starting to check for existing PR for branch %s in worktree: %s", branchName, worktreePath)

	cmd := newRepoCommand("gh", "pr", "list", "--head", branchName, "--json", "number")
	cmd.Dir = worktreePath
	output, err := g.executeWithRetryInDir(cmd, worktreePath, "check existing PR")

	if err != nil {
		log.Error("❌ Failed to check for existing PR: %v\nOutput: %s", err, string(output))
		return false, fmt.Errorf("failed to check for existing PR: %w\nOutput: %s", err, string(output))
	}

	outputStr := strings.TrimSpace(string(output))
	hasPR := outputStr != "[]" && outputStr != ""

	if hasPR {
		log.Info("✅ Found existing PR for branch: %s", branchName)
	} else {
		log.Info("✅ No existing PR found for branch: %s", branchName)
	}

	return hasPR, nil
}

// executeWithRetryInDir is like executeWithRetry but with explicit working directory.
// Rate limit errors use a longer backoff (up to 10 minutes) since GitHub rate limits reset on longer windows.
func (g *GitClient) executeWithRetryInDir(cmd *exec.Cmd, workDir, operationName string) ([]byte, error) {
	var output []byte
	var err error
	var rateLimitDetected bool

	retryBackoff := backoff.NewExponentialBackOff()
	retryBackoff.InitialInterval = 2 * time.Second
	retryBackoff.MaxInterval = 30 * time.Second
	retryBackoff.MaxElapsedTime = 2 * time.Minute
	retryBackoff.Multiplier = 2

	retryOperation := func() error {
		output, err = cmd.CombinedOutput()

		if err != nil && isRecoverableGHError(err, string(output)) {
			// On first rate limit detection, extend the backoff parameters
			if !rateLimitDetected && isRateLimitError(err, string(output)) {
				rateLimitDetected = true
				retryBackoff.MaxInterval = 60 * time.Second
				retryBackoff.MaxElapsedTime = 10 * time.Minute
				log.Info("⏳ GitHub API rate limit detected for %s, extending retry window to 10 minutes...", operationName)
			} else {
				log.Info("⏳ GitHub API recoverable error detected for %s, retrying...", operationName)
			}
			cmd = rebuildCommand(cmd)
			cmd.Dir = workDir
			return err
		}

		return nil
	}

	retryErr := backoff.Retry(retryOperation, retryBackoff)
	if retryErr != nil {
		if err != nil {
			return output, err
		}
		return output, retryErr
	}

	return output, err
}

// CreatePullRequestInWorktree creates a pull request from the specified worktree context
func (g *GitClient) CreatePullRequestInWorktree(worktreePath, title, body, baseBranch string) (string, error) {
	log.Info("📋 Starting to create pull request from worktree: %s", worktreePath)

	// Validate and truncate PR title if necessary
	validationResult := ValidateAndTruncatePRTitle(title, body)

	finalBody := body
	if validationResult.DescriptionPrefix != "" {
		log.Warn("⚠️ PR title exceeded %d characters, truncating", MaxGitHubPRTitleLength)
		finalBody = validationResult.DescriptionPrefix + body
	}

	cmd := newRepoCommand("gh", "pr", "create", "--title", validationResult.Title, "--body", finalBody, "--base", baseBranch)
	cmd.Dir = worktreePath
	output, err := g.executeWithRetryInDir(cmd, worktreePath, "create pull request")

	if err != nil {
		log.Error("❌ GitHub PR creation failed: %v\nOutput: %s", err, string(output))
		return "", fmt.Errorf("github pr creation failed: %w\nOutput: %s", err, string(output))
	}

	prURL := strings.TrimSpace(string(output))
	log.Info("✅ Successfully created pull request: %s", prURL)
	return prURL, nil
}

// GetPRURLInWorktree gets the PR URL for a branch from the worktree context
func (g *GitClient) GetPRURLInWorktree(worktreePath, branchName string) (string, error) {
	log.Info("📋 Starting to get PR URL for branch %s from worktree: %s", branchName, worktreePath)

	cmd := newRepoCommand("gh", "pr", "view", branchName, "--json", "url", "--jq", ".url")
	cmd.Dir = worktreePath
	output, err := g.executeWithRetryInDir(cmd, worktreePath, "get PR URL")

	if err != nil {
		log.Error("❌ Failed to get PR URL: %v\nOutput: %s", err, string(output))
		return "", fmt.Errorf("failed to get PR URL: %w\nOutput: %s", err, string(output))
	}

	prURL := strings.TrimSpace(string(output))
	log.Info("✅ PR URL: %s", prURL)
	return prURL, nil
}

// GetDefaultBranchInWorktree gets the default branch from the worktree context
func (g *GitClient) GetDefaultBranchInWorktree(worktreePath string) (string, error) {
	log.Info("📋 Starting to determine default branch from worktree: %s", worktreePath)

	cmd := newRepoCommand("git", "remote", "show", "origin")
	cmd.Dir = worktreePath
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to run git remote show origin: %v\nOutput: %s", err, string(output))
		return "", fmt.Errorf("failed to get remote information: %w\nOutput: %s", err, string(output))
	}

	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		trimmedLine := strings.TrimSpace(line)
		if strings.HasPrefix(trimmedLine, "HEAD branch:") {
			parts := strings.SplitN(trimmedLine, ":", 2)
			if len(parts) != 2 {
				return "", fmt.Errorf("unexpected format in remote show output: %s", trimmedLine)
			}

			branchName := strings.TrimSpace(parts[1])
			log.Info("✅ Default branch from worktree: %s", branchName)
			return branchName, nil
		}
	}

	return "", fmt.Errorf("could not determine default branch from remote show output")
}

// GetPRTitleInWorktree gets the PR title for a branch from the worktree context
func (g *GitClient) GetPRTitleInWorktree(worktreePath, branchName string) (string, error) {
	log.Info("📋 Starting to get PR title for branch %s from worktree: %s", branchName, worktreePath)

	cmd := newRepoCommand("gh", "pr", "view", branchName, "--json", "title", "--jq", ".title")
	cmd.Dir = worktreePath
	output, err := g.executeWithRetryInDir(cmd, worktreePath, "get PR title")

	if err != nil {
		log.Error("❌ Failed to get PR title: %v\nOutput: %s", err, string(output))
		return "", fmt.Errorf("failed to get PR title: %w\nOutput: %s", err, string(output))
	}

	title := strings.TrimSpace(string(output))
	log.Info("✅ PR title: %s", title)
	return title, nil
}

// GetPRDescriptionInWorktree gets the PR description for a branch from the worktree context
func (g *GitClient) GetPRDescriptionInWorktree(worktreePath, branchName string) (string, error) {
	log.Info("📋 Starting to get PR description for branch %s from worktree: %s", branchName, worktreePath)

	cmd := newRepoCommand("gh", "pr", "view", branchName, "--json", "body", "--jq", ".body")
	cmd.Dir = worktreePath
	output, err := g.executeWithRetryInDir(cmd, worktreePath, "get PR description")

	if err != nil {
		log.Error("❌ Failed to get PR description: %v\nOutput: %s", err, string(output))
		return "", fmt.Errorf("failed to get PR description: %w\nOutput: %s", err, string(output))
	}

	description := strings.TrimSpace(string(output))
	log.Info("✅ Got PR description")
	return description, nil
}

// UpdatePRTitleInWorktree updates the PR title for a branch from the worktree context
func (g *GitClient) UpdatePRTitleInWorktree(worktreePath, branchName, newTitle string) error {
	log.Info("📋 Starting to update PR title for branch %s from worktree: %s", branchName, worktreePath)

	// Get current description first in case we need to prepend overflow
	currentDescription, err := g.GetPRDescriptionInWorktree(worktreePath, branchName)
	if err != nil {
		log.Warn("⚠️ Failed to get current PR description: %v", err)
		currentDescription = ""
	}

	// Validate and truncate PR title if necessary
	validationResult := ValidateAndTruncatePRTitle(newTitle, currentDescription)

	if validationResult.DescriptionPrefix != "" {
		log.Warn("⚠️ PR title exceeded %d characters, truncating", MaxGitHubPRTitleLength)
		newDescription := validationResult.DescriptionPrefix + currentDescription
		if err := g.UpdatePRDescriptionInWorktree(worktreePath, branchName, newDescription); err != nil {
			return fmt.Errorf("failed to update PR description with overflow: %w", err)
		}
	}

	cmd := newRepoCommand("gh", "pr", "edit", branchName, "--title", validationResult.Title)
	cmd.Dir = worktreePath
	output, err := g.executeWithRetryInDir(cmd, worktreePath, "update PR title")

	if err != nil {
		log.Error("❌ Failed to update PR title: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("failed to update PR title: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully updated PR title")
	return nil
}

// UpdatePRDescriptionInWorktree updates the PR description for a branch from the worktree context
func (g *GitClient) UpdatePRDescriptionInWorktree(worktreePath, branchName, newDescription string) error {
	log.Info("📋 Starting to update PR description for branch %s from worktree: %s", branchName, worktreePath)

	cmd := newRepoCommand("gh", "pr", "edit", branchName, "--body", newDescription)
	cmd.Dir = worktreePath
	output, err := g.executeWithRetryInDir(cmd, worktreePath, "update PR description")

	if err != nil {
		log.Error("❌ Failed to update PR description: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("failed to update PR description: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully updated PR description")
	return nil
}

// FindPRTemplateInWorktree searches for GitHub PR template in the worktree
func (g *GitClient) FindPRTemplateInWorktree(worktreePath string) (string, error) {
	log.Info("🔍 Searching for GitHub PR template in worktree: %s", worktreePath)

	templatePaths := []string{
		"pull_request_template.md",
		"PULL_REQUEST_TEMPLATE.md",
		".github/pull_request_template.md",
		".github/PULL_REQUEST_TEMPLATE.md",
		"docs/pull_request_template.md",
		"docs/PULL_REQUEST_TEMPLATE.md",
		".github/PULL_REQUEST_TEMPLATE/pull_request_template.md",
	}

	for _, path := range templatePaths {
		fullPath := filepath.Join(worktreePath, path)
		if content, err := readRepoFile(worktreePath, path); err == nil {
			log.Info("✅ Found PR template at: %s", fullPath)
			return strings.TrimSpace(string(content)), nil
		}
	}

	log.Info("ℹ️ No PR template found in worktree")
	return "", nil
}

// =============================================================================
// Additional Worktree Pool Support Methods
// =============================================================================

// ResetHardInWorktreeToRef performs a git reset --hard to a specific ref in the worktree
func (g *GitClient) ResetHardInWorktreeToRef(worktreePath, ref string) error {
	log.Info("📋 Starting to reset worktree %s to ref %s", worktreePath, ref)

	cmd := newRepoCommand("git", "reset", "--hard", ref)
	cmd.Dir = worktreePath
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Git reset hard to ref failed in worktree: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("git reset hard to ref failed in worktree: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully reset worktree to ref %s", ref)
	return nil
}

// FastForwardToOriginInWorktree fetches origin/<branchName> and fast-forwards the worktree to it.
// A HEAD with commits that origin/<branchName> lacks stays where it is, and false is returned.
func (g *GitClient) FastForwardToOriginInWorktree(worktreePath, branchName string) (bool, error) {
	originRef := "origin/" + branchName

	fetch := newRepoCommand("git", "fetch", "origin", branchName)
	fetch.Dir = worktreePath
	if output, err := fetch.CombinedOutput(); err != nil {
		return false, fmt.Errorf("git fetch origin %s failed: %w\nOutput: %s", branchName, err, string(output))
	}

	isAncestor := newRepoCommand("git", "merge-base", "--is-ancestor", "HEAD", originRef)
	isAncestor.Dir = worktreePath
	if output, err := isAncestor.CombinedOutput(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return false, nil
		}
		return false, fmt.Errorf("git merge-base --is-ancestor HEAD %s failed: %w\nOutput: %s", originRef, err, string(output))
	}

	merge := newRepoCommand("git", "merge", "--ff-only", originRef)
	merge.Dir = worktreePath
	if output, err := merge.CombinedOutput(); err != nil {
		return false, fmt.Errorf("git merge --ff-only %s failed: %w\nOutput: %s", originRef, err, string(output))
	}
	log.Info("✅ Fast-forwarded worktree %s to %s", worktreePath, originRef)
	return true, nil
}

// RenameBranchInWorktree renames a branch within a worktree context
func (g *GitClient) RenameBranchInWorktree(worktreePath, oldBranch, newBranch string) error {
	log.Info("📋 Starting to rename branch %s to %s in worktree %s", oldBranch, newBranch, worktreePath)

	cmd := newRepoCommand("git", "branch", "-m", oldBranch, newBranch)
	cmd.Dir = worktreePath
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Branch rename failed in worktree: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("branch rename failed in worktree: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully renamed branch to %s", newBranch)
	return nil
}

// GetOriginCommit gets the commit hash of a branch on origin
func (g *GitClient) GetOriginCommit(branchName string) (string, error) {
	log.Info("📋 Starting to get origin commit for branch %s", branchName)

	cmd := newRepoCommand("git", "rev-parse", fmt.Sprintf("origin/%s", branchName))
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to get origin commit: %v\nOutput: %s", err, string(output))
		return "", fmt.Errorf("failed to get origin commit: %w\nOutput: %s", err, string(output))
	}

	commitHash := strings.TrimSpace(string(output))
	log.Info("✅ Origin commit for %s: %s", branchName, commitHash[:8])
	return commitHash, nil
}

// MoveWorktree moves a worktree to a new path using git worktree move.
// This properly updates git's internal tracking unlike a simple os.Rename.
func (g *GitClient) MoveWorktree(oldPath, newPath string) error {
	log.Info("📋 Starting to move worktree from %s to %s", oldPath, newPath)

	cmd := newRepoCommand("git", "worktree", "move", oldPath, newPath)
	g.setWorkDir(cmd)
	output, err := cmd.CombinedOutput()

	if err != nil {
		log.Error("❌ Failed to move worktree: %v\nOutput: %s", err, string(output))
		return fmt.Errorf("failed to move worktree: %w\nOutput: %s", err, string(output))
	}

	log.Info("✅ Successfully moved worktree to %s", newPath)
	return nil
}
