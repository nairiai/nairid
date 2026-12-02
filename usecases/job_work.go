package usecases

import (
	"fmt"

	"nairid/clients"
	"nairid/core/log"
)

// SavedWorkCommitMessage is the commit message of files nairid saves after a turn, or before the next one.
const SavedWorkCommitMessage = "WIP: work saved by Nairi"

// StoppedWorkCommitMessage is the commit message of files nairid saves after a turn was stopped,
// timed out or failed.
const StoppedWorkCommitMessage = stoppedWorkCommitMessage

// SavedWork says what SaveJobWork did.
type SavedWork struct {
	Branch     string // the branch the folder is on afterwards; "" when it stays on no branch
	Pushed     bool
	CommitHash string // the commit that was pushed
}

// SaveJobWork saves the work in dir ("" for the repository itself) that is not on GitHub. Files that
// are not committed are committed with commitMessage, and the branch is pushed. On a branch nairid may
// not push, or on no branch, the work first moves to a new job branch at the same commit. jobBranch is
// the branch nairid made for the job. released is asked right before the push. Nothing is forced, and
// whatever fails leaves the work in the folder.
func (g *GitUseCase) SaveJobWork(dir, jobBranch, commitMessage string, released func() bool) (SavedWork, error) {
	repoContext := g.appState.GetRepositoryContext()
	if !repoContext.IsRepoMode {
		return SavedWork{Branch: jobBranch}, nil
	}
	if dir == "" {
		dir = repoContext.RepoPath
	}
	work, err := g.gitClient.FolderWorkIn(dir)
	if err != nil {
		return SavedWork{}, err
	}
	saved := SavedWork{Branch: work.Branch}
	var target *clients.PushTarget
	switch {
	case work.Branch != "":
		saved.Branch, target, err = g.branchToPush(dir, work.Branch, jobBranch)
		if err != nil {
			return SavedWork{Branch: work.Branch}, err
		}
	case work.Unsaved():
		saved.Branch, err = g.newJobBranchIn(dir)
		if err != nil {
			return saved, err
		}
	}
	if !work.Unsaved() {
		return saved, nil
	}
	if work.Dirty {
		if err := g.gitClient.AddAllInWorktree(dir); err != nil {
			return saved, fmt.Errorf("failed to stage the work: %w", err)
		}
		if err := g.gitClient.CommitInWorktree(dir, commitMessage); err != nil {
			return saved, fmt.Errorf("failed to commit the work: %w", err)
		}
	}
	if released != nil && released() {
		return saved, ErrJobReleased
	}
	if err := g.gitClient.PushBranchFromWorktree(dir, saved.Branch, jobBranch, target); err != nil {
		return saved, fmt.Errorf("failed to push the work: %w", err)
	}
	saved.Pushed = true
	saved.CommitHash, err = g.gitClient.GetLatestCommitHashInWorktree(dir)
	if err != nil {
		log.Warn("⚠️ Pushed branch %s but could not read its commit: %v", saved.Branch, err)
	}
	return saved, nil
}

func (g *GitUseCase) newJobBranchIn(dir string) (string, error) {
	branch, err := g.generateRandomBranchName()
	if err != nil {
		return "", fmt.Errorf("failed to generate branch name: %w", err)
	}
	if err := g.gitClient.CreateAndCheckoutBranchInWorktree(dir, branch); err != nil {
		return "", fmt.Errorf("failed to move the work off no branch: %w", err)
	}
	log.Warn("🌿 The work is on no branch; it goes to the new branch %s", branch)
	return branch, nil
}

// FolderWork says what dir ("" for the repository itself) holds that is not on GitHub.
func (g *GitUseCase) FolderWork(dir string) (clients.FolderWork, error) {
	return g.gitClient.FolderWorkIn(g.folder(dir))
}

// SetWorkAside puts the files dir has that are not committed onto the stash, under name.
func (g *GitUseCase) SetWorkAside(dir, name string) error {
	return g.gitClient.StashWorkIn(g.folder(dir), name)
}

// BringWorkBack puts the stash entry named name back into dir. It reports whether there was one.
func (g *GitUseCase) BringWorkBack(dir, name string) (bool, error) {
	return g.gitClient.RestoreStashIn(g.folder(dir), name)
}

// OpenPullRequestOfBranch asks GitHub for the open PR of branch, from dir.
func (g *GitUseCase) OpenPullRequestOfBranch(dir, branch string) (*clients.OpenPullRequest, error) {
	return g.gitClient.OpenPullRequestOfBranch(g.folder(dir), branch)
}

// RepositoryURL is the web address of origin, for commit links.
func (g *GitUseCase) RepositoryURL(dir string) (string, error) {
	return g.gitClient.GetRemoteURLInWorktree(g.folder(dir))
}

func (g *GitUseCase) folder(dir string) string {
	if dir == "" {
		return g.appState.GetRepositoryContext().RepoPath
	}
	return dir
}

// JobWorkStashName names the stash entry of a job's work that could not be saved, so the job's next
// turn finds it again.
func JobWorkStashName(jobID string) string {
	return "nairid: work of job " + jobID + " that could not be saved"
}

// SetAsideStashName names the stash entry of files that are no job's work to save.
func SetAsideStashName(jobID string) string {
	return "nairid: set aside before a turn of job " + jobID
}
