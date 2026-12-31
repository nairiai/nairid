package usecases

import (
	"fmt"
	"os"
	"path/filepath"

	"nairid/clients"
	"nairid/core/log"
)

// RebuildJobWorktree makes the worktree of a job again after the clean-up removed it, at the same path, because
// Claude Code finds a session by the folder it ran in. It checks out the job's branch, or a new branch from the
// default one when that branch is gone here and on GitHub. It returns the branch it is on, and where the folder
// that was still at the path is now, if any.
func (g *GitUseCase) RebuildJobWorktree(worktreePath, branchName string) (branch, keptPath string, err error) {
	log.Info("📋 Starting to rebuild worktree %s for branch %s", worktreePath, branchName)
	if g.worktreePool != nil {
		if err := g.worktreePool.waitForInitialFill(); err != nil {
			return "", "", err
		}
	}
	g.InstallPushGuard()
	if err := g.gitClient.PruneWorktrees(); err != nil {
		log.Warn("⚠️ Failed to prune worktrees: %v", err)
	}
	if err := clients.EnsureWorktreeBaseDir(filepath.Dir(worktreePath)); err != nil {
		return "", "", fmt.Errorf("failed to create worktree base directory: %w", err)
	}
	base, newBranch, err := g.whereJobBranchIs(branchName)
	if err != nil {
		return "", "", err
	}
	if g.worktreePool != nil {
		g.worktreePool.LockBranches()
		defer g.worktreePool.UnlockBranches()
	}
	if keptPath, err = g.moveUnlistedFolderAside(worktreePath); err != nil {
		return "", "", err
	}
	if base == "" {
		err = g.gitClient.AddWorktreeForBranch(worktreePath, branchName)
	} else {
		err = g.gitClient.CreateWorktree(worktreePath, newBranch, base)
	}
	if err != nil {
		g.putOldFolderBack(keptPath, worktreePath)
		return "", "", fmt.Errorf("failed to rebuild worktree: %w", err)
	}
	if base == "origin/"+branchName {
		if err := g.gitClient.SetUpstreamInWorktree(worktreePath, newBranch, base); err != nil {
			log.Warn("⚠️ Branch %s does not follow GitHub's: %v", newBranch, err)
		}
	}
	log.Info("✅ Rebuilt worktree %s on branch %s", worktreePath, newBranch)
	return newBranch, keptPath, nil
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
// of uncommitted work, so it is moved, and stays for oldFolderKeptFor. It returns where, "" when there was none.
func (g *GitUseCase) moveUnlistedFolderAside(worktreePath string) (string, error) {
	registered, err := g.gitClient.WorktreeRegistered(worktreePath)
	if err != nil {
		return "", err
	}
	if registered {
		return "", fmt.Errorf("worktree %s already exists", worktreePath)
	}
	keptPath, err := g.keepExistingWorktree(worktreePath, oldFolderMark)
	if err != nil {
		return "", fmt.Errorf("failed to move the leftover folder aside: %w", err)
	}
	return keptPath, nil
}

// putOldFolderBack undoes moveUnlistedFolderAside, so the next try finds the folder and tells the agent about it.
func (g *GitUseCase) putOldFolderBack(keptPath, worktreePath string) {
	if keptPath == "" {
		return
	}
	if _, err := os.Lstat(worktreePath); !os.IsNotExist(err) {
		log.Warn("⚠️ The old folder of %s stays at %s: its path is taken", worktreePath, keptPath)
		return
	}
	if err := os.Rename(keptPath, worktreePath); err != nil {
		log.Error("❌ Failed to move %s back to %s: %v", keptPath, worktreePath, err)
	}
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
