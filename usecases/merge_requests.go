package usecases

import (
	"context"
	"errors"

	"nairid/clients"
)

// ErrGitLabNotAsked means glab cannot be used, so GitLab was not asked and nothing is known of the merge requests
// of the branch. The start warned once; a lookup does not warn again.
var ErrGitLabNotAsked = errors.New("glab cannot be used, so GitLab was not asked")

// OpenPullRequestOfBranchOn is OpenPullRequestOfBranchWithin for the repo at address, whose folder is dir. A repo
// on GitLab gives the open merge request of branch, asked of the host and the project of address. Any other repo
// asks GitHub from dir, as before.
func (g *GitUseCase) OpenPullRequestOfBranchOn(ctx context.Context, dir string, address clients.RepoAddress, branch string) (*clients.OpenPullRequest, error) {
	if address.Kind != clients.RepoKindGitLab {
		return g.OpenPullRequestOfBranchWithin(ctx, dir, branch)
	}
	if !g.GlabCanLookUp() {
		return nil, ErrGitLabNotAsked
	}
	return g.gitClient.OpenMergeRequestOfBranchWithin(ctx, address, branch)
}

// PullRequestsOfBranchOn is PullRequestsOfBranchWithin for the repo at address, whose folder is dir. A repo on
// GitLab gives the merge requests of branch, asked of the host and the project of address.
func (g *GitUseCase) PullRequestsOfBranchOn(ctx context.Context, dir string, address clients.RepoAddress, branch string) ([]clients.BranchPullRequest, error) {
	return g.pullRequestsOfBranchWith(ctx, g.gitClient, g.folder(dir), address, branch)
}

// pullRequestsOfBranchWith asks GitHub once with gh, from folder, for the PRs of branch, unless the repo at
// address is on GitLab.
func (g *GitUseCase) pullRequestsOfBranchWith(
	ctx context.Context, gh *clients.GitClient, folder string, address clients.RepoAddress, branch string,
) ([]clients.BranchPullRequest, error) {
	if address.Kind != clients.RepoKindGitLab {
		return gh.PullRequestsOfBranchWithin(ctx, folder, branch)
	}
	if !g.GlabCanLookUp() {
		return nil, ErrGitLabNotAsked
	}
	return g.gitClient.MergeRequestsOfBranchWithin(ctx, address, branch)
}

func (g *GitUseCase) branchHasPullRequestOn(ctx context.Context, folder string, address clients.RepoAddress, branch string) (bool, error) {
	if address.Kind != clients.RepoKindGitLab {
		return g.gitClient.BranchHasPullRequestWithin(ctx, folder, branch)
	}
	if !g.GlabCanLookUp() {
		return false, ErrGitLabNotAsked
	}
	return g.gitClient.BranchHasMergeRequestWithin(ctx, address, branch)
}
