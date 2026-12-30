package usecases

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"nairid/clients"
	"nairid/core/log"
)

// SavedWorkCommitMessage is the commit message of files nairid saves after a turn, or before the next one.
const SavedWorkCommitMessage = "WIP: work saved by Nairi"

// StoppedWorkCommitMessage is the commit message of files nairid saves after a turn was stopped,
// timed out or failed.
const StoppedWorkCommitMessage = stoppedWorkCommitMessage

// Why a save failed, in words nairid chose. Git's own text goes to the log only.
var (
	ErrWorkNotStaged = errors.New("the files could not be added")
	ErrCommitRefused = errors.New("the commit was refused")
	ErrPushRefused   = errors.New("the push was refused")
	// ErrFolderNotRead: git could not say what the folder holds, so nothing in it was touched.
	ErrFolderNotRead = errors.New("the folder could not be read")
)

// SavedWork says what SaveJobWork did.
type SavedWork struct {
	Branch     string // the job's branch afterwards: never one nairid may not push
	Pushed     bool
	CommitHash string // the commit that was pushed
	FilesLeft  bool   // files that are not committed are still in the folder
}

// SaveJobWork saves the work in dir ("" for the repository itself) that is not on GitHub. Files that
// are not committed are committed with commitMessage, and the branch is pushed. On a branch nairid may
// not push, or on no branch, the work first moves to a new job branch at the same commit. jobBranch is
// the branch nairid made for the job. released is asked right before the commit and the push. Nothing
// is forced, and whatever fails leaves the work in the folder. With nothing to save, nothing moves.
func (g *GitUseCase) SaveJobWork(dir, jobBranch, commitMessage string, released func() bool) (SavedWork, error) {
	return g.SaveJobWorkWithin(context.Background(), dir, jobBranch, commitMessage, released)
}

// SaveJobWorkWithin is SaveJobWork whose push is stopped once ctx ends. The work then stays in the
// folder, committed on its branch. Once ctx has ended, nothing in the folder is changed.
func (g *GitUseCase) SaveJobWorkWithin(ctx context.Context, dir, jobBranch, commitMessage string, released func() bool) (SavedWork, error) {
	repoContext := g.appState.GetRepositoryContext()
	if !repoContext.IsRepoMode {
		return SavedWork{Branch: jobBranch}, nil
	}
	if dir == "" {
		dir = repoContext.RepoPath
	}
	work, err := g.gitClient.FolderWorkIn(dir)
	if err != nil {
		return SavedWork{Branch: jobBranch, FilesLeft: true}, fmt.Errorf("%w: %w", ErrFolderNotRead, err)
	}
	if !work.Unsaved() {
		return SavedWork{Branch: g.branchToLookUp(dir, work.Branch, jobBranch)}, nil
	}
	if released != nil && released() {
		return SavedWork{Branch: jobBranch, FilesLeft: work.Dirty}, ErrJobReleased
	}
	saved := SavedWork{Branch: jobBranch, FilesLeft: work.Dirty}
	if err := ctx.Err(); err != nil {
		return saved, fmt.Errorf("no time was left to save the work: %w", err)
	}
	var target *clients.PushTarget
	if work.Branch != "" {
		branch, pushTarget, err := g.branchToPush(dir, work.Branch, jobBranch)
		if err != nil {
			return saved, err
		}
		saved.Branch, target = branch, pushTarget
	} else {
		branch, err := g.newJobBranchIn(dir)
		if err != nil {
			return saved, err
		}
		saved.Branch = branch
	}
	if saved.Branch != work.Branch {
		// The work moved to a branch nairid made here, which is the job's branch from now on.
		jobBranch = saved.Branch
	}
	if work.Dirty {
		if err := g.gitClient.AddAllInWorktree(dir); err != nil {
			return saved, fmt.Errorf("%w: %w", ErrWorkNotStaged, err)
		}
		if err := g.gitClient.CommitInWorktree(dir, commitMessage); err != nil {
			return saved, fmt.Errorf("%w: %w", ErrCommitRefused, err)
		}
		saved.FilesLeft = false
	}
	if released != nil && released() {
		return saved, ErrJobReleased
	}
	if err := g.gitClient.PushBranchFromWorktreeWithin(ctx, dir, saved.Branch, jobBranch, target); err != nil {
		return saved, fmt.Errorf("%w: %w", ErrPushRefused, err)
	}
	saved.Pushed = true
	saved.CommitHash, err = g.gitClient.GetLatestCommitHashInWorktree(dir)
	if err != nil {
		log.Warn("⚠️ Pushed branch %s but could not read its commit: %v", saved.Branch, err)
	}
	return saved, nil
}

// branchToLookUp is, with nothing to save, the branch whose open PR may be the job's: the folder's
// branch, or the job's branch when the folder is on no branch or on the default branch.
func (g *GitUseCase) branchToLookUp(dir, folderBranch, jobBranch string) string {
	if folderBranch == "" || folderBranch == jobBranch {
		return jobBranch
	}
	defaultBranch := cmp.Or(g.gitClient.LearnPushTarget(dir).DefaultBranch(), g.gitClient.DefaultBranchKnownLocally(dir))
	if strings.EqualFold(defaultBranch, folderBranch) {
		return jobBranch
	}
	return folderBranch
}

// MoveWorkOffConflictingBranch runs after the pull of the job's branch in dir ("" for the repository
// itself) stopped on clients.ErrPullConflict and was undone. The job keeps its commits: they move to a
// new job branch in the same folder, which the end-of-turn save pushes. The branch it left stays as
// GitHub and the folder had it.
func (g *GitUseCase) MoveWorkOffConflictingBranch(dir string) (string, error) {
	branch, err := g.generateRandomBranchName()
	if err != nil {
		return "", fmt.Errorf("failed to generate branch name: %w", err)
	}
	if err := g.gitClient.CreateAndCheckoutBranchInWorktree(g.folder(dir), branch); err != nil {
		return "", fmt.Errorf("failed to move the work to a new branch: %w", err)
	}
	log.Warn("🌿 The job's commits conflict with new commits on GitHub; they go to the new branch %s", branch)
	return branch, nil
}

// UndoStoppedPull undoes a pull in dir ("" for the repository itself) that stopped and was not undone.
// See clients.GitClient.UndoStoppedPullIn.
func (g *GitUseCase) UndoStoppedPull(dir string) error {
	return g.gitClient.UndoStoppedPullIn(g.folder(dir))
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

// WorkStateOf names what dir ("" for the repository itself) holds: the commit it is on and a hash of its files
// that are not committed, as git status lists them. "" when git cannot tell.
func (g *GitUseCase) WorkStateOf(dir string) string {
	dir = g.folder(dir)
	commit, err := g.gitClient.GetLatestCommitHashInWorktree(dir)
	if err != nil {
		return ""
	}
	status, err := g.gitClient.ExecInDir(dir, "status", "--porcelain", "--untracked-files=all", "--ignore-submodules=dirty")
	if err != nil {
		return ""
	}
	files := sha256.Sum256([]byte(status))
	return commit + " " + hex.EncodeToString(files[:8])
}

// FolderWork says what dir ("" for the repository itself) holds that is not on GitHub.
func (g *GitUseCase) FolderWork(dir string) (clients.FolderWork, error) {
	return g.gitClient.FolderWorkIn(g.folder(dir))
}

// SetWorkAside moves the files dir has that are not committed under nairid's set-aside refs for owner.
func (g *GitUseCase) SetWorkAside(dir, owner string) (bool, error) {
	return g.gitClient.SetAsideIn(g.folder(dir), owner)
}

// LeaveForDefaultBranch checks out the default branch in the repository itself, the branch a new job starts
// from, without pulling and without moving any branch: the branch it leaves keeps its commits. The default
// branch is the one the clone knows, or else the one origin names.
func (g *GitUseCase) LeaveForDefaultBranch() error {
	dir := g.folder("")
	name := cmp.Or(g.gitClient.DefaultBranchKnownLocally(dir), g.gitClient.LearnPushTarget(dir).DefaultBranch())
	if name == "" {
		return errors.New("the default branch is not known")
	}
	return g.gitClient.CheckoutBranch(name)
}

// KeepCommitsOnNoBranch keeps the commit dir is on under nairid's kept refs, for a folder on no branch
// that is about to be removed.
func (g *GitUseCase) KeepCommitsOnNoBranch(dir string) error {
	return g.gitClient.KeepHeadIn(g.folder(dir))
}

// BringWorkBack puts owner's set-aside work back into dir, oldest first, only while dir holds nothing
// else. Either every piece goes back and only then are their refs dropped, or the folder is brought
// back to what it held before and every piece is returned, still set aside.
func (g *GitUseCase) BringWorkBack(dir, owner string) (stuck []clients.SetAsideWork, err error) {
	dir = g.folder(dir)
	pieces, err := g.gitClient.SetAsideWorkOf(dir, owner)
	if err != nil || len(pieces) == 0 {
		return nil, err
	}
	if work, err := g.gitClient.FolderWorkIn(dir); err != nil || work.Dirty {
		return pieces, err
	}
	for _, piece := range pieces {
		if err := g.gitClient.PutBackIn(dir, piece); err != nil {
			log.Warn("⚠️ Set-aside work %s does not go back cleanly: %v", piece.Ref, err)
			if undoErr := g.gitClient.UndoPutBack(dir); undoErr != nil {
				return pieces, fmt.Errorf("failed to undo a partial put-back: %w", undoErr)
			}
			return pieces, nil
		}
	}
	for _, piece := range pieces {
		if err := g.gitClient.ForgetSetAside(dir, piece); err != nil {
			log.Warn("⚠️ Set-aside work %s is back in the folder; failed to drop its ref: %v", piece.Ref, err)
		}
	}
	return nil, nil
}

// SaveSetAsideOnNewBranch turns set-aside work that does not go back cleanly into a commit on a new
// job branch, made in a folder of its own at the commit the work was set aside from, and pushes it.
// The set-aside ref is dropped only once the branch is on GitHub.
func (g *GitUseCase) SaveSetAsideOnNewBranch(dir string, piece clients.SetAsideWork, jobBranch, commitMessage string) (SavedWork, error) {
	dir = g.folder(dir)
	branch, err := g.generateRandomBranchName()
	if err != nil {
		return SavedWork{Branch: jobBranch}, err
	}
	base, err := g.GetWorktreeBasePath()
	if err != nil {
		return SavedWork{Branch: jobBranch}, err
	}
	folder := filepath.Join(base, "set-aside-"+strings.TrimPrefix(branch, "nairid/"))
	if err := g.gitClient.CreateWorktree(folder, branch, piece.Commit+"^1"); err != nil {
		return SavedWork{Branch: jobBranch}, err
	}
	defer func() {
		if err := g.gitClient.RemoveWorktree(folder); err != nil {
			log.Warn("⚠️ Failed to remove %s: %v", folder, err)
		}
	}()
	if err := g.gitClient.PutBackIn(folder, piece); err != nil {
		return SavedWork{Branch: jobBranch}, fmt.Errorf("%w: %w", ErrWorkNotStaged, err)
	}
	saved, err := g.SaveJobWork(folder, branch, commitMessage, nil)
	if err != nil {
		return saved, err
	}
	if err := g.gitClient.ForgetSetAside(dir, piece); err != nil {
		log.Warn("⚠️ Work of %s is on %s; failed to drop its set-aside ref: %v", piece.Ref, branch, err)
	}
	return saved, nil
}

// OpenPullRequestOfBranch asks GitHub for the open PR of branch, from dir.
func (g *GitUseCase) OpenPullRequestOfBranch(dir, branch string) (*clients.OpenPullRequest, error) {
	return g.OpenPullRequestOfBranchWithin(context.Background(), dir, branch)
}

// OpenPullRequestOfBranchWithin is OpenPullRequestOfBranch stopped once ctx ends.
func (g *GitUseCase) OpenPullRequestOfBranchWithin(ctx context.Context, dir, branch string) (*clients.OpenPullRequest, error) {
	return g.gitClient.OpenPullRequestOfBranchWithin(ctx, g.folder(dir), branch)
}

// PullRequestAt asks GitHub for the PR behind a link, with gh run in dir.
func (g *GitUseCase) PullRequestAt(ctx context.Context, dir, url string) (*clients.LinkedPullRequest, error) {
	return g.gitClient.PullRequestAt(ctx, g.folder(dir), url)
}

// JobBranchPushedWithoutAnyPR says whether all of this is true now for the folder dir ("" for the repository
// itself): it is on branch; branch is where origin's copy of it is, as the clone last saw origin, and holds a
// commit made after the second the job began that origin's default branch does not have; GitHub has branch
// now at that same commit; and branch has no PR, open, merged or closed. GitHub is asked last, once with gh
// and once with git ls-remote, and only when the rest holds. A question that fails or outlasts ctx is an error.
func (g *GitUseCase) JobBranchPushedWithoutAnyPR(ctx context.Context, dir, branch string, jobBegan time.Time) (bool, error) {
	folder := g.folder(dir)
	if branch == "" || g.gitClient.CurrentBranchIn(folder) != branch {
		return false, nil
	}
	commit := g.gitClient.PushedCommitWithWorkAfterIn(folder, branch, jobBegan)
	if commit == "" {
		return false, nil
	}
	if hasPullRequest, err := g.gitClient.BranchHasPullRequestWithin(ctx, folder, branch); err != nil || hasPullRequest {
		return false, err
	}
	onGitHub, err := g.gitClient.BranchCommitOnOriginWithin(ctx, folder, branch)
	if err != nil {
		return false, err
	}
	return onGitHub == commit, nil
}

// PullRequestsOfBranch asks GitHub once, from dir, for the PRs of branch.
func (g *GitUseCase) PullRequestsOfBranch(dir, branch string) ([]clients.BranchPullRequest, error) {
	return g.gitClient.PullRequestsOfBranch(g.folder(dir), branch)
}

// PullRequestsOfBranchWithin is PullRequestsOfBranch that also stops once ctx ends.
func (g *GitUseCase) PullRequestsOfBranchWithin(ctx context.Context, dir, branch string) ([]clients.BranchPullRequest, error) {
	return g.gitClient.PullRequestsOfBranchWithin(ctx, g.folder(dir), branch)
}

// StartFreshBranch puts dir on a new job branch made from origin's newest default branch, and returns
// it, when every commit of oldBranch is on GitHub. Those of a merged or closed PR are, also after its
// branch was deleted. Without such a PR, a branch deleted on GitHub keeps only what other branches of
// origin hold. The old branch keeps all its commits, and git refuses the switch rather than drop a
// file. The fetch prunes, so a branch deleted on GitHub no longer counts its commits as on GitHub.
func (g *GitUseCase) StartFreshBranch(dir, oldBranch string, pullRequest clients.BranchPullRequest) (string, error) {
	dir = g.folder(dir)
	notOnGitHub, err := g.gitClient.CommitsNotOnGitHub(dir, oldBranch, pullRequest.Number > 0, pullRequest.HeadCommit)
	if err != nil {
		return "", err
	}
	if notOnGitHub > 0 {
		return "", fmt.Errorf("%d commits of the branch are not on GitHub", notOnGitHub)
	}
	if err := g.gitClient.FetchOrigin(); err != nil {
		return "", err
	}
	defaultBranch := cmp.Or(g.gitClient.LearnPushTarget(dir).DefaultBranch(), g.gitClient.DefaultBranchKnownLocally(dir))
	if defaultBranch == "" {
		return "", errors.New("the default branch is not known")
	}
	branch, err := g.generateRandomBranchName()
	if err != nil {
		return "", fmt.Errorf("failed to generate branch name: %w", err)
	}
	if g.worktreePool != nil {
		g.worktreePool.LockBranches()
		defer g.worktreePool.UnlockBranches()
	}
	if err := g.gitClient.CheckoutNewBranchFromOrigin(dir, branch, defaultBranch); err != nil {
		return "", err
	}
	return branch, nil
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

// NoJob owns the set-aside files that are no job's work: a person's file, or a look-only job's. They
// are never pushed and never brought back by nairid.
const NoJob = "no-job"
