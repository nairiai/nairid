package clients

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// setupTestGitRepo creates a temporary git repository for testing
func setupTestGitRepo(t *testing.T) (string, func()) {
	t.Helper()

	// Create temp directory
	tmpDir, err := os.MkdirTemp("", "git-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}

	// Initialize git repo
	cmd := exec.Command("git", "init")
	cmd.Dir = tmpDir
	if err := cmd.Run(); err != nil {
		_ = os.RemoveAll(tmpDir)
		t.Fatalf("Failed to init git repo: %v", err)
	}

	// Configure git user for commits
	configCmds := [][]string{
		{"git", "config", "user.email", "test@example.com"},
		{"git", "config", "user.name", "Test User"},
	}
	for _, cmdArgs := range configCmds {
		cmd := exec.Command(cmdArgs[0], cmdArgs[1:]...)
		cmd.Dir = tmpDir
		if err := cmd.Run(); err != nil {
			_ = os.RemoveAll(tmpDir)
			t.Fatalf("Failed to configure git: %v", err)
		}
	}

	// Create initial commit
	readmePath := filepath.Join(tmpDir, "README.md")
	if err := os.WriteFile(readmePath, []byte("# Test Repo\n"), 0644); err != nil {
		_ = os.RemoveAll(tmpDir)
		t.Fatalf("Failed to create README: %v", err)
	}

	cmd = exec.Command("git", "add", "README.md")
	cmd.Dir = tmpDir
	if err := cmd.Run(); err != nil {
		_ = os.RemoveAll(tmpDir)
		t.Fatalf("Failed to add README: %v", err)
	}

	cmd = exec.Command("git", "commit", "-m", "Initial commit")
	cmd.Dir = tmpDir
	if err := cmd.Run(); err != nil {
		_ = os.RemoveAll(tmpDir)
		t.Fatalf("Failed to commit: %v", err)
	}

	cleanup := func() {
		_ = os.RemoveAll(tmpDir)
	}

	return tmpDir, cleanup
}

func TestRemoteBranchExists_NonExistentRemote(t *testing.T) {
	repoPath, cleanup := setupTestGitRepo(t)
	defer cleanup()

	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return repoPath })

	// Test checking for a remote branch when no remote is configured
	// This should return an error since git ls-remote needs a remote
	_, err := client.RemoteBranchExists("some-branch")
	if err == nil {
		t.Error("Expected error when checking remote branch without remote configured, got nil")
	}
}

func TestRemoteBranchExists_WithRemote(t *testing.T) {
	// This test requires a real git repository with remote
	// Skip if not in a git repo or if origin remote doesn't exist
	cmd := exec.Command("git", "remote", "get-url", "origin")
	if err := cmd.Run(); err != nil {
		t.Skip("Skipping test: no origin remote configured")
	}

	client := NewGitClient()
	// Use current directory (should be in nairid repo)
	client.SetRepoPathProvider(func() string { return "" })

	// Test with a branch name that likely doesn't exist
	exists, err := client.RemoteBranchExists("nonexistent-branch-12345-test")
	if err != nil {
		t.Fatalf("Unexpected error checking remote branch: %v", err)
	}

	if exists {
		t.Error("Expected nonexistent branch to return false, got true")
	}
}

func TestGetLocalBranches_EmptyRepo(t *testing.T) {
	repoPath, cleanup := setupTestGitRepo(t)
	defer cleanup()

	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return repoPath })

	branches, err := client.GetLocalBranches()
	if err != nil {
		t.Fatalf("Failed to get local branches: %v", err)
	}

	// Should have at least the main/master branch
	if len(branches) == 0 {
		t.Error("Expected at least one branch, got 0")
	}

	// Check that main or master is in the list
	hasDefaultBranch := false
	for _, branch := range branches {
		if branch == "main" || branch == "master" {
			hasDefaultBranch = true
			break
		}
	}

	if !hasDefaultBranch {
		t.Errorf("Expected main or master branch in list, got: %v", branches)
	}
}

func TestGetLocalBranches_WithMultipleBranches(t *testing.T) {
	repoPath, cleanup := setupTestGitRepo(t)
	defer cleanup()

	// Create additional branches
	branchNames := []string{"feature/test", "bugfix/issue-123"}
	for _, branchName := range branchNames {
		cmd := exec.Command("git", "branch", branchName)
		cmd.Dir = repoPath
		if err := cmd.Run(); err != nil {
			t.Fatalf("Failed to create branch %s: %v", branchName, err)
		}
	}

	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return repoPath })

	branches, err := client.GetLocalBranches()
	if err != nil {
		t.Fatalf("Failed to get local branches: %v", err)
	}

	// Should have at least 3 branches (main/master + 2 created)
	if len(branches) < 3 {
		t.Errorf("Expected at least 3 branches, got %d", len(branches))
	}

	// Check that our created branches are in the list
	for _, expectedBranch := range branchNames {
		found := false
		for _, branch := range branches {
			if branch == expectedBranch {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("Expected branch %s in list, got: %v", expectedBranch, branches)
		}
	}
}

func TestCheckoutBranch_ExistingBranch(t *testing.T) {
	repoPath, cleanup := setupTestGitRepo(t)
	defer cleanup()

	// Create a test branch
	branchName := "test-branch"
	cmd := exec.Command("git", "branch", branchName)
	cmd.Dir = repoPath
	if err := cmd.Run(); err != nil {
		t.Fatalf("Failed to create branch: %v", err)
	}

	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return repoPath })

	// Checkout the branch
	err := client.CheckoutBranch(branchName)
	if err != nil {
		t.Fatalf("Failed to checkout branch: %v", err)
	}

	// Verify we're on the correct branch
	cmd = exec.Command("git", "branch", "--show-current")
	cmd.Dir = repoPath
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("Failed to get current branch: %v", err)
	}

	currentBranch := strings.TrimSpace(string(output))
	if currentBranch != branchName {
		t.Errorf("Expected current branch to be %s, got %s", branchName, currentBranch)
	}
}

func TestCheckoutBranch_NonExistentBranch(t *testing.T) {
	repoPath, cleanup := setupTestGitRepo(t)
	defer cleanup()

	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return repoPath })

	// Try to checkout non-existent branch
	err := client.CheckoutBranch("nonexistent-branch")
	if err == nil {
		t.Error("Expected error when checking out non-existent branch, got nil")
	}

	if !strings.Contains(err.Error(), "git checkout failed") {
		t.Errorf("Expected 'git checkout failed' in error, got: %v", err)
	}
}

func TestDeleteLocalBranch_ExistingBranch(t *testing.T) {
	repoPath, cleanup := setupTestGitRepo(t)
	defer cleanup()

	// Create and then delete a branch
	branchName := "branch-to-delete"
	cmd := exec.Command("git", "branch", branchName)
	cmd.Dir = repoPath
	if err := cmd.Run(); err != nil {
		t.Fatalf("Failed to create branch: %v", err)
	}

	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return repoPath })

	// Delete the branch
	err := client.DeleteLocalBranch(branchName)
	if err != nil {
		t.Fatalf("Failed to delete branch: %v", err)
	}

	// Verify branch is gone
	branches, err := client.GetLocalBranches()
	if err != nil {
		t.Fatalf("Failed to get local branches: %v", err)
	}

	for _, branch := range branches {
		if branch == branchName {
			t.Errorf("Branch %s should have been deleted but still exists", branchName)
		}
	}
}

func TestDeleteLocalBranch_NonExistentBranch(t *testing.T) {
	repoPath, cleanup := setupTestGitRepo(t)
	defer cleanup()

	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return repoPath })

	// Try to delete non-existent branch
	err := client.DeleteLocalBranch("nonexistent-branch")
	if err == nil {
		t.Error("Expected error when deleting non-existent branch, got nil")
	}
}

// ============ isRateLimitError Tests ============

func TestIsRateLimitError_NilError(t *testing.T) {
	if isRateLimitError(nil, "") {
		t.Error("Expected false for nil error")
	}
}

func TestIsRateLimitError_RateLimitErrors(t *testing.T) {
	tests := []struct {
		name   string
		err    string
		output string
	}{
		{
			"graphql rate limit in output",
			"exit status 1",
			"GraphQL: API rate limit already exceeded for installation ID 92312766.",
		},
		{
			"rate limit in error",
			"API rate limit exceeded",
			"",
		},
		{
			"secondary rate limit in output",
			"exit status 1",
			"You have exceeded a secondary rate limit",
		},
		{
			"abuse detection in output",
			"exit status 1",
			"You have triggered an abuse detection mechanism",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if !isRateLimitError(fmt.Errorf("%s", tc.err), tc.output) {
				t.Errorf("Expected rate limit for err=%q output=%q", tc.err, tc.output)
			}
		})
	}
}

func TestIsRateLimitError_NonRateLimitErrors(t *testing.T) {
	tests := []struct {
		name   string
		err    string
		output string
	}{
		{"timeout", "connection timeout", ""},
		{"generic error", "something went wrong", ""},
		{"not found", "exit status 1", "not found"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if isRateLimitError(fmt.Errorf("%s", tc.err), tc.output) {
				t.Errorf("Expected non-rate-limit for err=%q output=%q", tc.err, tc.output)
			}
		})
	}
}

// ============ isRecoverableGHError Tests ============

func TestIsRecoverableGHError_NilError(t *testing.T) {
	if isRecoverableGHError(nil, "") {
		t.Error("Expected false for nil error")
	}
}

func TestIsRecoverableGHError_NetworkErrors(t *testing.T) {
	tests := []struct {
		name   string
		err    string
		output string
	}{
		{"timeout in error", "connection timeout", ""},
		{"dial tcp in error", "dial tcp 1.2.3.4:443: i/o timeout", ""},
		{"context deadline in error", "context deadline exceeded", ""},
		{"timeout in output", "exit status 1", "i/o timeout"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if !isRecoverableGHError(fmt.Errorf("%s", tc.err), tc.output) {
				t.Errorf("Expected recoverable for err=%q output=%q", tc.err, tc.output)
			}
		})
	}
}

func TestIsRecoverableGHError_RateLimitErrors(t *testing.T) {
	tests := []struct {
		name   string
		err    string
		output string
	}{
		{
			"graphql rate limit in output",
			"exit status 1",
			"GraphQL: API rate limit already exceeded for installation ID 92312766.",
		},
		{
			"rate limit in error",
			"API rate limit exceeded",
			"",
		},
		{
			"secondary rate limit in output",
			"exit status 1",
			"You have exceeded a secondary rate limit",
		},
		{
			"abuse detection in output",
			"exit status 1",
			"You have triggered an abuse detection mechanism",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if !isRecoverableGHError(fmt.Errorf("%s", tc.err), tc.output) {
				t.Errorf("Expected recoverable for err=%q output=%q", tc.err, tc.output)
			}
		})
	}
}

func TestIsRecoverableGHError_NonRecoverableErrors(t *testing.T) {
	tests := []struct {
		name   string
		err    string
		output string
	}{
		{"generic error", "something went wrong", ""},
		{"not found", "exit status 1", "not found"},
		{"permission denied", "exit status 1", "permission denied"},
		{"invalid branch", "exit status 128", "fatal: invalid reference"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if isRecoverableGHError(fmt.Errorf("%s", tc.err), tc.output) {
				t.Errorf("Expected non-recoverable for err=%q output=%q", tc.err, tc.output)
			}
		})
	}
}

// ============ Worktree Tests ============

func TestCreateWorktree(t *testing.T) {
	repoPath, cleanup := setupTestGitRepo(t)
	defer cleanup()

	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return repoPath })

	// Create a worktree directory
	worktreePath := filepath.Join(os.TempDir(), "worktree-test-"+t.Name())
	defer func() { _ = os.RemoveAll(worktreePath) }()

	branchName := "test-worktree-branch"
	err := client.CreateWorktree(worktreePath, branchName, "")
	if err != nil {
		t.Fatalf("Failed to create worktree: %v", err)
	}

	// Verify worktree exists
	if _, err := os.Stat(worktreePath); os.IsNotExist(err) {
		t.Error("Worktree directory was not created")
	}

	// Verify it contains git files
	gitFile := filepath.Join(worktreePath, ".git")
	if _, err := os.Stat(gitFile); os.IsNotExist(err) {
		t.Error("Worktree .git file was not created")
	}

	// Verify branch was created
	cmd := exec.Command("git", "branch", "--show-current")
	cmd.Dir = worktreePath
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("Failed to get current branch in worktree: %v", err)
	}

	currentBranch := strings.TrimSpace(string(output))
	if currentBranch != branchName {
		t.Errorf("Expected worktree branch to be %s, got %s", branchName, currentBranch)
	}
}

func TestCreateWorktree_ExistingBranch(t *testing.T) {
	repoPath, cleanup := setupTestGitRepo(t)
	defer cleanup()

	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return repoPath })

	// First create a branch
	branchName := "existing-branch"
	cmd := exec.Command("git", "branch", branchName)
	cmd.Dir = repoPath
	if err := cmd.Run(); err != nil {
		t.Fatalf("Failed to create branch: %v", err)
	}

	// Try to create worktree with existing branch name - should fail
	worktreePath := filepath.Join(os.TempDir(), "worktree-test-"+t.Name())
	defer func() { _ = os.RemoveAll(worktreePath) }()

	err := client.CreateWorktree(worktreePath, branchName, "")
	if err == nil {
		t.Error("Expected error when creating worktree with existing branch name, got nil")
	}
}

func TestRemoveWorktree(t *testing.T) {
	repoPath, cleanup := setupTestGitRepo(t)
	defer cleanup()

	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return repoPath })

	// Create a worktree first
	worktreePath := filepath.Join(os.TempDir(), "worktree-test-"+t.Name())
	branchName := "worktree-to-remove"

	err := client.CreateWorktree(worktreePath, branchName, "")
	if err != nil {
		t.Fatalf("Failed to create worktree: %v", err)
	}

	// Verify worktree exists
	if _, err := os.Stat(worktreePath); os.IsNotExist(err) {
		t.Fatal("Worktree was not created")
	}

	// Remove the worktree
	err = client.RemoveWorktree(worktreePath)
	if err != nil {
		t.Fatalf("Failed to remove worktree: %v", err)
	}

	// Verify worktree directory is gone
	if _, err := os.Stat(worktreePath); !os.IsNotExist(err) {
		t.Error("Worktree directory should be removed")
	}
}

func TestListWorktrees(t *testing.T) {
	repoPath, cleanup := setupTestGitRepo(t)
	defer cleanup()

	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return repoPath })

	// Initially should have just the main worktree
	worktrees, err := client.ListWorktrees()
	if err != nil {
		t.Fatalf("Failed to list worktrees: %v", err)
	}

	if len(worktrees) != 1 {
		t.Errorf("Expected 1 worktree (main), got %d", len(worktrees))
	}

	// Create additional worktrees
	worktreePaths := []string{
		filepath.Join(os.TempDir(), "worktree-test-1-"+t.Name()),
		filepath.Join(os.TempDir(), "worktree-test-2-"+t.Name()),
	}
	for i, wtPath := range worktreePaths {
		defer func() { _ = os.RemoveAll(wtPath) }()
		branchName := "test-branch-" + strings.ReplaceAll(t.Name(), "/", "-") + "-" + string(rune('a'+i))
		if err := client.CreateWorktree(wtPath, branchName, ""); err != nil {
			t.Fatalf("Failed to create worktree %s: %v", wtPath, err)
		}
	}

	// List again
	worktrees, err = client.ListWorktrees()
	if err != nil {
		t.Fatalf("Failed to list worktrees after creation: %v", err)
	}

	if len(worktrees) != 3 {
		t.Errorf("Expected 3 worktrees, got %d", len(worktrees))
	}
}

func TestWorktreeExists(t *testing.T) {
	repoPath, cleanup := setupTestGitRepo(t)
	defer cleanup()

	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return repoPath })

	// Non-existent worktree should return false
	nonExistentPath := filepath.Join(os.TempDir(), "nonexistent-worktree-"+t.Name())
	if client.WorktreeExists(nonExistentPath) {
		t.Error("WorktreeExists should return false for non-existent path")
	}

	// Create a worktree
	worktreePath := filepath.Join(os.TempDir(), "worktree-exists-test-"+t.Name())
	defer func() { _ = os.RemoveAll(worktreePath) }()
	branchName := "worktree-exists-branch"

	if err := client.CreateWorktree(worktreePath, branchName, ""); err != nil {
		t.Fatalf("Failed to create worktree: %v", err)
	}

	// Now it should exist
	if !client.WorktreeExists(worktreePath) {
		t.Error("WorktreeExists should return true for existing worktree")
	}
}

func TestPruneWorktrees(t *testing.T) {
	repoPath, cleanup := setupTestGitRepo(t)
	defer cleanup()

	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return repoPath })

	// Create a worktree
	worktreePath := filepath.Join(os.TempDir(), "worktree-prune-test-"+t.Name())
	branchName := "worktree-prune-branch"

	if err := client.CreateWorktree(worktreePath, branchName, ""); err != nil {
		t.Fatalf("Failed to create worktree: %v", err)
	}

	// Manually delete the worktree directory (simulating stale worktree)
	if err := os.RemoveAll(worktreePath); err != nil {
		t.Fatalf("Failed to manually remove worktree dir: %v", err)
	}

	// Prune should clean up the stale entry
	err := client.PruneWorktrees()
	if err != nil {
		t.Fatalf("Failed to prune worktrees: %v", err)
	}

	// List worktrees - should only have main
	worktrees, err := client.ListWorktrees()
	if err != nil {
		t.Fatalf("Failed to list worktrees after prune: %v", err)
	}

	if len(worktrees) != 1 {
		t.Errorf("Expected 1 worktree after prune (main only), got %d", len(worktrees))
	}
}

func TestWorktreeGitOperations(t *testing.T) {
	repoPath, cleanup := setupTestGitRepo(t)
	defer cleanup()

	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return repoPath })

	// Create a worktree
	worktreePath := filepath.Join(os.TempDir(), "worktree-ops-test-"+t.Name())
	defer func() { _ = os.RemoveAll(worktreePath) }()
	branchName := "worktree-ops-branch"

	if err := client.CreateWorktree(worktreePath, branchName, ""); err != nil {
		t.Fatalf("Failed to create worktree: %v", err)
	}

	// Test AddAllInWorktree
	testFile := filepath.Join(worktreePath, "test-file.txt")
	if err := os.WriteFile(testFile, []byte("test content"), 0644); err != nil {
		t.Fatalf("Failed to create test file: %v", err)
	}

	if err := client.AddAllInWorktree(worktreePath); err != nil {
		t.Fatalf("Failed to add all in worktree: %v", err)
	}

	// Verify file is staged
	cmd := exec.Command("git", "status", "--porcelain")
	cmd.Dir = worktreePath
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("Failed to get git status: %v", err)
	}

	if !strings.Contains(string(output), "A  test-file.txt") {
		t.Errorf("Expected test-file.txt to be staged, got: %s", string(output))
	}

	// Test CommitInWorktree
	if err := client.CommitInWorktree(worktreePath, "Test commit"); err != nil {
		t.Fatalf("Failed to commit in worktree: %v", err)
	}

	// Verify commit was made
	cmd = exec.Command("git", "log", "--oneline", "-1")
	cmd.Dir = worktreePath
	output, err = cmd.Output()
	if err != nil {
		t.Fatalf("Failed to get git log: %v", err)
	}

	if !strings.Contains(string(output), "Test commit") {
		t.Errorf("Expected commit message 'Test commit', got: %s", string(output))
	}

	// Test HasUncommittedChangesInWorktree (should be false after commit)
	hasChanges, err := client.HasUncommittedChangesInWorktree(worktreePath)
	if err != nil {
		t.Fatalf("Failed to check for uncommitted changes: %v", err)
	}
	if hasChanges {
		t.Error("Expected no uncommitted changes after commit")
	}

	// Make another change to test HasUncommittedChanges returning true
	if err := os.WriteFile(testFile, []byte("modified content"), 0644); err != nil {
		t.Fatalf("Failed to modify test file: %v", err)
	}

	hasChanges, err = client.HasUncommittedChangesInWorktree(worktreePath)
	if err != nil {
		t.Fatalf("Failed to check for uncommitted changes: %v", err)
	}
	if !hasChanges {
		t.Error("Expected uncommitted changes after modifying file")
	}
}

// setupTestGitRepoWithBareOrigin creates a working clone of a bare origin repo
// for testing FetchOrigin behavior. Returns the clone path, a helper to run
// commands inside the bare origin, and a cleanup function.
func setupTestGitRepoWithBareOrigin(t *testing.T) (clonePath string, originGit func(args ...string) (string, error), cleanup func()) {
	t.Helper()

	originDir, err := os.MkdirTemp("", "git-origin-bare-*")
	if err != nil {
		t.Fatalf("Failed to create origin temp dir: %v", err)
	}

	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", originDir).CombinedOutput(); err != nil {
		_ = os.RemoveAll(originDir)
		t.Fatalf("Failed to init bare origin: %v\nOutput: %s", err, string(out))
	}

	// Seed the bare origin with an initial commit on main via a throwaway clone.
	seedDir, err := os.MkdirTemp("", "git-seed-*")
	if err != nil {
		_ = os.RemoveAll(originDir)
		t.Fatalf("Failed to create seed temp dir: %v", err)
	}
	runIn := func(dir string, args ...string) error {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("git %s in %s: %w\n%s", strings.Join(args, " "), dir, err, string(out))
		}
		return nil
	}
	if err := runIn("", "clone", originDir, seedDir); err != nil {
		_ = os.RemoveAll(originDir)
		_ = os.RemoveAll(seedDir)
		t.Fatalf("Failed to seed clone: %v", err)
	}
	for _, args := range [][]string{
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Test User"},
		{"checkout", "-b", "main"},
		{"commit", "--allow-empty", "-m", "initial"},
		{"push", "-u", "origin", "main"},
	} {
		if err := runIn(seedDir, args...); err != nil {
			_ = os.RemoveAll(originDir)
			_ = os.RemoveAll(seedDir)
			t.Fatalf("Seed setup failed: %v", err)
		}
	}
	_ = os.RemoveAll(seedDir)

	cloneDir, err := os.MkdirTemp("", "git-clone-*")
	if err != nil {
		_ = os.RemoveAll(originDir)
		t.Fatalf("Failed to create clone temp dir: %v", err)
	}
	if err := runIn("", "clone", originDir, cloneDir); err != nil {
		_ = os.RemoveAll(originDir)
		_ = os.RemoveAll(cloneDir)
		t.Fatalf("Failed to clone: %v", err)
	}
	for _, args := range [][]string{
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Test User"},
	} {
		if err := runIn(cloneDir, args...); err != nil {
			_ = os.RemoveAll(originDir)
			_ = os.RemoveAll(cloneDir)
			t.Fatalf("Clone config failed: %v", err)
		}
	}

	originGit = func(args ...string) (string, error) {
		full := append([]string{"--git-dir=" + originDir}, args...)
		cmd := exec.Command("git", full...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	cleanup = func() {
		_ = os.RemoveAll(cloneDir)
		_ = os.RemoveAll(originDir)
	}

	return cloneDir, originGit, cleanup
}

// TestFetchOrigin_PrunesStaleRefsOnDFConflict reproduces the production bug
// where a stale local remote-tracking ref blocks fetching a new nested branch
// under the same path. Without --prune, git refuses the fetch with
// "unable to update local ref" because it cannot have both a file and a
// directory at the same path under refs/remotes/origin. With --prune, the
// stale parent ref is removed before the nested ref is written.
func TestFetchOrigin_PrunesStaleRefsOnDFConflict(t *testing.T) {
	clonePath, originGit, cleanup := setupTestGitRepoWithBareOrigin(t)
	defer cleanup()

	mainSHAOut, err := originGit("rev-parse", "refs/heads/main")
	if err != nil {
		t.Fatalf("Failed to get main SHA on origin: %v", err)
	}
	mainSHA := strings.TrimSpace(mainSHAOut)

	if _, err := originGit("update-ref", "refs/heads/mark-flaky", mainSHA); err != nil {
		t.Fatalf("Failed to create mark-flaky on origin: %v", err)
	}

	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return clonePath })

	if err := client.FetchOrigin(); err != nil {
		t.Fatalf("Initial fetch should succeed: %v", err)
	}

	if out, err := exec.Command("git", "-C", clonePath, "rev-parse", "refs/remotes/origin/mark-flaky").CombinedOutput(); err != nil {
		t.Fatalf("Expected refs/remotes/origin/mark-flaky to exist after first fetch, got error: %v\n%s", err, string(out))
	}

	if _, err := originGit("update-ref", "-d", "refs/heads/mark-flaky"); err != nil {
		t.Fatalf("Failed to delete mark-flaky on origin: %v", err)
	}
	if _, err := originGit("update-ref", "refs/heads/mark-flaky/customer-book-and-repeat", mainSHA); err != nil {
		t.Fatalf("Failed to create nested branch on origin: %v", err)
	}

	if err := client.FetchOrigin(); err != nil {
		t.Fatalf("FetchOrigin should prune stale parent ref and succeed, got: %v", err)
	}

	if out, err := exec.Command("git", "-C", clonePath, "rev-parse", "refs/remotes/origin/mark-flaky").CombinedOutput(); err == nil {
		t.Errorf("Expected stale refs/remotes/origin/mark-flaky to be pruned, but rev-parse succeeded: %s", string(out))
	}

	if out, err := exec.Command("git", "-C", clonePath, "rev-parse", "refs/remotes/origin/mark-flaky/customer-book-and-repeat").CombinedOutput(); err != nil {
		t.Fatalf("Expected nested ref to be fetched, got error: %v\n%s", err, string(out))
	}
}

// A hung `git fetch` must time out instead of blocking its caller (the worktree pool's
// replenisher, or the sync fallback) forever.
func TestFetchOrigin_TimesOutInsteadOfHangingForever(t *testing.T) {
	clonePath, _, cleanup := setupTestGitRepoWithBareOrigin(t)
	defer cleanup()

	// A git wrapper that hangs on fetch and passes everything else through, so SetUp's
	// own git calls above still worked before this point.
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not found: %v", err)
	}
	dir := t.TempDir()
	script := `#!/bin/sh
case "$1" in
fetch)
	exec sleep 300
	;;
esac
exec "` + realGit + `" "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0755); err != nil {
		t.Fatalf("Failed to write git wrapper: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	original := FetchOriginTimeout
	FetchOriginTimeout = 200 * time.Millisecond
	defer func() { FetchOriginTimeout = original }()

	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return clonePath })

	start := time.Now()
	err = client.FetchOrigin()
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("Expected FetchOrigin to return an error for a hung fetch")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("Expected a timeout error, got: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Errorf("Expected FetchOrigin to return promptly after the timeout, took %s", elapsed)
	}
}

// WaitDelay must bound a detached child holding the fetch's output pipes open.
func TestFetchOrigin_TimesOutDespiteDetachedDescendantHoldingPipesOpen(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid not available")
	}

	clonePath, _, cleanup := setupTestGitRepoWithBareOrigin(t)
	defer cleanup()

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not found: %v", err)
	}
	dir := t.TempDir()
	script := `#!/bin/sh
case "$1" in
fetch)
	setsid sh -c 'sleep 30' &
	exec sleep 30
	;;
esac
exec "` + realGit + `" "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0755); err != nil {
		t.Fatalf("Failed to write git wrapper: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	originalTimeout, originalWaitDelay := FetchOriginTimeout, FetchOriginWaitDelay
	FetchOriginTimeout = 200 * time.Millisecond
	FetchOriginWaitDelay = 300 * time.Millisecond
	defer func() { FetchOriginTimeout, FetchOriginWaitDelay = originalTimeout, originalWaitDelay }()

	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return clonePath })

	start := time.Now()
	err = client.FetchOrigin()
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("Expected FetchOrigin to return an error for a hung fetch")
	}
	if elapsed > 2*time.Second {
		t.Errorf("Expected FetchOrigin to return promptly despite the detached descendant, took %s", elapsed)
	}
}

func TestParsePRMergedBy(t *testing.T) {
	tests := []struct {
		name     string
		json     string
		expected string
	}{
		{
			name:     "prefers full name",
			json:     `{"mergedBy":{"id":"abc","is_bot":false,"login":"guillaumewrobel","name":"Guillaume Wrobel"}}`,
			expected: "Guillaume Wrobel",
		},
		{
			name:     "falls back to login when name empty",
			json:     `{"mergedBy":{"login":"guillaumewrobel","name":""}}`,
			expected: "guillaumewrobel",
		},
		{
			name:     "falls back to login when name whitespace",
			json:     `{"mergedBy":{"login":"octocat","name":"   "}}`,
			expected: "octocat",
		},
		{
			name:     "empty when mergedBy null (PR not merged)",
			json:     `{"mergedBy":null}`,
			expected: "",
		},
		{
			name:     "empty on malformed json",
			json:     `not json`,
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parsePRMergedBy([]byte(tt.json))
			if got != tt.expected {
				t.Errorf("parsePRMergedBy(%q) = %q, want %q", tt.json, got, tt.expected)
			}
		})
	}
}

func TestRedactURLCredentials(t *testing.T) {
	cases := map[string]string{
		"https://x-access-token:ghs_abc123@github.com/org/repo.git": "https://github.com/org/repo.git",
		"https://user:pass@github.com/org/repo":                     "https://github.com/org/repo",
		"unsupported remote URL format: http://tok@host/x":          "unsupported remote URL format: http://host/x",
		"https://github.com/org/repo.git":                           "https://github.com/org/repo.git",
		"git@github.com:org/repo.git":                               "git@github.com:org/repo.git",
	}
	for in, want := range cases {
		if got := RedactURLCredentials(in); got != want {
			t.Errorf("RedactURLCredentials(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestPullLatestInWorktree_ResumesWithUncommittedChanges covers a job interrupted
// mid-edit (pod kill / OOM): the worktree is left dirty while origin moved on.
// The pull must succeed and keep the interrupted edits, instead of failing with
// "cannot pull with rebase: You have unstaged changes" forever.
func TestPullLatestInWorktree_ResumesWithUncommittedChanges(t *testing.T) {
	clonePath, _, cleanup := setupTestGitRepoWithBareOrigin(t)
	defer cleanup()

	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}

	run(clonePath, "checkout", "-b", "job-branch")
	if err := os.WriteFile(filepath.Join(clonePath, "tracked.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(clonePath, "add", "tracked.txt")
	run(clonePath, "commit", "-m", "add tracked")
	run(clonePath, "push", "-u", "origin", "job-branch")

	// Origin moves ahead from a second clone.
	other, err := os.MkdirTemp("", "git-other-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(other) }()
	originURL, err := exec.Command("git", "-C", clonePath, "remote", "get-url", "origin").Output()
	if err != nil {
		t.Fatal(err)
	}
	run("", "clone", "--branch", "job-branch", strings.TrimSpace(string(originURL)), other)
	run(other, "config", "user.email", "test@example.com")
	run(other, "config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(other, "remote.txt"), []byte("remote\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(other, "add", "remote.txt")
	run(other, "commit", "-m", "remote change")
	run(other, "push")

	// The interrupted job's uncommitted work: one staged, one unstaged edit.
	if err := os.WriteFile(filepath.Join(clonePath, "tracked.txt"), []byte("v2-interrupted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clonePath, "README.md"), []byte("staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(clonePath, "add", "README.md")

	if err := NewGitClient().PullLatestInWorktree(clonePath); err != nil {
		t.Fatalf("PullLatestInWorktree with dirty tree: %v", err)
	}

	if _, err := os.Stat(filepath.Join(clonePath, "remote.txt")); err != nil {
		t.Errorf("remote commit not pulled: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(clonePath, "tracked.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "v2-interrupted\n" {
		t.Errorf("interrupted edit lost: got %q", got)
	}
	if out, _ := exec.Command("git", "-C", clonePath, "stash", "list").Output(); len(out) != 0 {
		t.Errorf("autostash left an entry behind: %s", out)
	}
}

// TestPullLatestInWorktree_AutostashConflictResetsTree covers an interrupted edit
// to the same line the remote changed: git exits 0 but leaves conflict markers,
// which would make every later pull fail on unmerged files.
func TestPullLatestInWorktree_AutostashConflictResetsTree(t *testing.T) {
	clonePath, _, cleanup := setupTestGitRepoWithBareOrigin(t)
	defer cleanup()

	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	run(clonePath, "checkout", "-b", "job-branch")
	write(filepath.Join(clonePath, "f.txt"), "base\n")
	run(clonePath, "add", "f.txt")
	run(clonePath, "commit", "-m", "add f")
	run(clonePath, "push", "-u", "origin", "job-branch")

	other, err := os.MkdirTemp("", "git-other-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(other) }()
	originURL, err := exec.Command("git", "-C", clonePath, "remote", "get-url", "origin").Output()
	if err != nil {
		t.Fatal(err)
	}
	run("", "clone", "--branch", "job-branch", strings.TrimSpace(string(originURL)), other)
	run(other, "config", "user.email", "test@example.com")
	run(other, "config", "user.name", "Test User")
	write(filepath.Join(other, "f.txt"), "remote\n")
	run(other, "commit", "-am", "remote edit")
	run(other, "push")

	write(filepath.Join(clonePath, "f.txt"), "interrupted\n")

	client := NewGitClient()
	err = client.PullLatestInWorktree(clonePath)
	if !errors.Is(err, ErrAutostashConflict) {
		t.Fatalf("want ErrAutostashConflict, got %v", err)
	}
	// The error is shown to the user, so the git output stays in the log.
	if err.Error() != ErrAutostashConflict.Error() {
		t.Errorf("error carries more than the user message: %q", err)
	}

	got, _ := os.ReadFile(filepath.Join(clonePath, "f.txt"))
	if string(got) != "remote\n" {
		t.Errorf("tree not reset to pulled HEAD: f.txt = %q", got)
	}
	if out, _ := exec.Command("git", "-C", clonePath, "status", "--porcelain").Output(); len(out) != 0 {
		t.Errorf("tree not clean after recovery: %s", out)
	}
	stash, _ := exec.Command("git", "-C", clonePath, "stash", "show", "-p", "stash@{0}").Output()
	if !strings.Contains(string(stash), "+interrupted") {
		t.Errorf("interrupted edit not kept in stash: %s", stash)
	}

	if err := client.PullLatestInWorktree(clonePath); err != nil {
		t.Errorf("next resume pull should succeed, got %v", err)
	}
}
