package usecases

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"nairid/clients"
	"nairid/core/log"
)

// RebuildJobWorktree makes the worktree of a job again after the clean-up removed it, at the same path, because
// Claude Code finds a session by the folder it ran in. It checks out the job's branch, or a new branch from the
// default one when that branch is gone here and on GitHub. It returns the branch it is on. A folder that was
// still at the path is in OldFolders after this.
func (g *GitUseCase) RebuildJobWorktree(worktreePath, branchName string) (string, error) {
	log.Info("📋 Starting to rebuild worktree %s for branch %s", worktreePath, branchName)
	if g.worktreePool != nil {
		if err := g.worktreePool.waitForInitialFill(); err != nil {
			return "", err
		}
	}
	g.InstallPushGuard()
	if err := g.gitClient.PruneWorktrees(); err != nil {
		log.Warn("⚠️ Failed to prune worktrees: %v", err)
	}
	if err := clients.EnsureWorktreeBaseDir(filepath.Dir(worktreePath)); err != nil {
		return "", fmt.Errorf("failed to create worktree base directory: %w", err)
	}
	base, newBranch, err := g.whereJobBranchIs(branchName)
	if err != nil {
		return "", err
	}
	if g.worktreePool != nil {
		g.worktreePool.LockBranches()
		defer g.worktreePool.UnlockBranches()
	}
	if err := g.moveUnlistedFolderAside(worktreePath); err != nil {
		return "", err
	}
	if base == "" {
		err = g.gitClient.AddWorktreeForBranch(worktreePath, branchName)
	} else {
		err = g.gitClient.CreateWorktree(worktreePath, newBranch, base)
	}
	if err != nil {
		return "", fmt.Errorf("failed to rebuild worktree: %w", err)
	}
	if base == "origin/"+branchName {
		if err := g.gitClient.SetUpstreamInWorktree(worktreePath, newBranch, base); err != nil {
			log.Warn("⚠️ Branch %s does not follow GitHub's: %v", newBranch, err)
		}
	}
	log.Info("✅ Rebuilt worktree %s on branch %s", worktreePath, newBranch)
	return newBranch, nil
}

// whereJobBranchIs returns what to make the job's branch from: "" when the branch is here, GitHub's copy of it,
// or the default branch for a branch with a new name. A failed lookup is an error, not a new branch.
func (g *GitUseCase) whereJobBranchIs(branchName string) (base, branch string, err error) {
	here, err := g.BranchExists(branchName)
	if err != nil {
		return "", "", err
	}
	if here {
		return "", branchName, nil
	}
	onGitHub, err := g.gitClient.RemoteBranchExists("refs/heads/" + branchName)
	if err != nil {
		return "", "", err
	}
	if onGitHub {
		if err := g.fetchBranch(branchName); err != nil {
			return "", "", err
		}
		return "origin/" + branchName, branchName, nil
	}
	log.Warn("⚠️ Branch %s is gone here and on GitHub, using a new one", branchName)
	defaultBranch, err := g.gitClient.GetDefaultBranch()
	if err != nil {
		return "", "", fmt.Errorf("failed to get default branch: %w", err)
	}
	if err := g.fetchBranch(defaultBranch); err != nil {
		return "", "", err
	}
	if branch, err = g.generateRandomBranchName(); err != nil {
		return "", "", fmt.Errorf("failed to generate branch name: %w", err)
	}
	return "origin/" + defaultBranch, branch, nil
}

// fetchBranch holds the pool's repo lock, since the pool fetches in the same clone.
func (g *GitUseCase) fetchBranch(branch string) error {
	if g.worktreePool != nil {
		g.worktreePool.LockMainRepo()
		defer g.worktreePool.UnlockMainRepo()
	}
	return g.gitClient.FetchOriginBranch(branch)
}

// moveUnlistedFolderAside makes room at the worktree's path. A folder git no longer lists can hold the only copy
// of uncommitted work, so it is moved, and stays for oldFolderKeptFor.
func (g *GitUseCase) moveUnlistedFolderAside(worktreePath string) error {
	registered, err := g.gitClient.WorktreeRegistered(worktreePath)
	if err != nil {
		return err
	}
	if registered {
		return fmt.Errorf("worktree %s already exists", worktreePath)
	}
	if err := g.keepExistingWorktree(worktreePath, oldFolderMark); err != nil {
		return fmt.Errorf("failed to move the leftover folder aside: %w", err)
	}
	return nil
}

// OldFolders returns where rebuilds moved the earlier folders of a job, while they are kept. It reads the disk,
// so a failed try or a restart in between forgets none.
func OldFolders(worktreePath string) []string {
	entries, err := os.ReadDir(filepath.Dir(worktreePath))
	if err != nil {
		return nil
	}
	var folders []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), filepath.Base(worktreePath)+oldFolderMark) && keptRecently(entry.Name()) {
			folders = append(folders, filepath.Join(filepath.Dir(worktreePath), entry.Name()))
		}
	}
	return folders
}

// BranchIsGone says whether a branch is neither here nor on GitHub.
func (g *GitUseCase) BranchIsGone(branchName string) (bool, error) {
	here, err := g.BranchExists(branchName)
	if err != nil || here {
		return false, err
	}
	onGitHub, err := g.gitClient.RemoteBranchExists("refs/heads/" + branchName)
	return err == nil && !onGitHub, err
}
