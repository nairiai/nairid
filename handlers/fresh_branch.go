package handlers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"nairid/clients"
	"nairid/core/log"
	"nairid/models"
	"nairid/usecases"
)

// startFreshBranchIfPRIsDone runs before a follow-up turn of a job that may change code, once its folder
// is ready. GitHub is asked once for the PRs of the job's branch. When the job's PR was merged or
// closed, or the branch was deleted on GitHub, and every commit of the branch is on GitHub, the folder
// moves to a fresh branch from the default branch, and the PR is no longer the job's open PR. The old
// branch keeps all its commits. It returns the note for the agent, "" when nothing moved. On any
// failure the turn runs on the old branch.
func (mh *MessageHandler) startFreshBranchIfPRIsDone(job *models.JobData, branchDeleted bool) string {
	if job.Mode == models.AgentModeAsk {
		return ""
	}
	home := mh.gitUseCase.HomeRepo()
	pullRequests, err := mh.gitUseCase.PullRequestsOfBranchOn(context.Background(), job.WorktreePath, home, job.BranchName)
	if lookupFailed(err) {
		log.Warn("⚠️ Failed to look up the PRs of job %s: %v", job.JobID, err)
	}
	ended := endedPullRequestOf(models.JobData{StartedAt: job.StartedAt, PullRequests: knownRequests(*job, home)}, pullRequests)
	if ended.Number == 0 && !branchDeleted {
		return ""
	}
	oldBranch := job.BranchName
	newBranch, err := mh.gitUseCase.StartFreshBranch(job.WorktreePath, oldBranch, ended)
	if err != nil {
		log.Warn("⚠️ Job %s stays on branch %s: %v", job.JobID, oldBranch, err)
		return ""
	}
	log.Info("🌿 Job %s moved from branch %s to the fresh branch %s", job.JobID, oldBranch, newBranch)
	job.BranchName, job.PullRequestID = newBranch, ""
	job.MergeRequestID = ""
	if ended.Number > 0 {
		return fmt.Sprintf(wordsOf(home).requestEnded, ended.Number, ended.State, branchForText(oldBranch))
	}
	return fmt.Sprintf(wordsOf(home).branchDeleted, branchForText(oldBranch))
}

// startFreshBranchesInJobFolder is startFreshBranchIfPRIsDone for each repo of a job laid out in a job folder,
// once its repo folders are ready. GitHub is asked only about a repo whose branch it has, as the clone last saw
// it, or that has a PR the job knows. All lookups together take at most PullRequestLookupTimeout, as the one
// lookup of a one-repo job does; a repo not asked in time stays on its branch. A repo whose PR of this job was
// merged or closed moves to a fresh branch, stored right away. It returns the notes for the agent, one line per
// repo that moved, "" when none did. A repo that cannot move stays as it is, and the turn runs there.
func (mh *MessageHandler) startFreshBranchesInJobFolder(job *models.JobData) string {
	if job.Mode == models.AgentModeAsk {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), clients.PullRequestLookupTimeout)
	defer cancel()
	var notes []string
	moved := map[string]string{}
	for i, repo := range job.Repos {
		if err := usecases.CheckJobRepoFolder(job.WorktreePath, repo); err != nil {
			log.Warn("⚠️ Not looking up the PRs of %s of job %s: %v", repo.Repo, job.JobID, err)
			continue
		}
		if len(repo.PullRequests) == 0 && !mh.gitUseCase.BranchIsOnGitHub(repo.WorktreePath, repo.BranchName) {
			continue
		}
		if ctx.Err() != nil {
			log.Warn("⚠️ Not looking up the PRs of %s of job %s: the lookups before its turn took %s", repo.Repo, job.JobID, clients.PullRequestLookupTimeout)
			continue
		}
		pullRequests, err := mh.gitUseCase.PullRequestsOfBranchOn(ctx, repo.WorktreePath, usecases.JobRepoAddress(repo), repo.BranchName)
		if lookupFailed(err) {
			log.Warn("⚠️ Failed to look up the PRs of job %s in %s: %v", job.JobID, repo.Repo, err)
		}
		if err != nil {
			continue
		}
		ended := endedPullRequestOf(models.JobData{StartedAt: job.StartedAt, PullRequests: repo.PullRequests}, pullRequests)
		if ended.Number == 0 {
			continue
		}
		newBranch, err := mh.jobFolders.StartFreshBranch(repo, ended)
		if err != nil {
			log.Warn("⚠️ Job %s stays on branch %s in %s: %v", job.JobID, repo.BranchName, repo.Repo, err)
			continue
		}
		log.Info("🌿 Job %s moved from branch %s to the fresh branch %s in %s", job.JobID, repo.BranchName, newBranch, repo.Repo)
		job.Repos[i].BranchName = newBranch
		moved[repo.Repo] = newBranch
		notes = append(notes, fmt.Sprintf(repoPullRequestEndedNote, ended.Number, ended.State, repoInText(repo.Repo), branchForText(repo.BranchName)))
	}
	if len(moved) == 0 {
		return ""
	}
	if _, err := mh.appState.ChangeJob(job.JobID, func(stored *models.JobData) {
		for i := range stored.Repos {
			if branch, ok := moved[stored.Repos[i].Repo]; ok {
				stored.Repos[i].BranchName = branch
			}
		}
	}); err != nil {
		log.Error("❌ Failed to store the fresh branches of job %s: %v", job.JobID, err)
	}
	return strings.Join(notes, "\n")
}

// endedPullRequestOf is the newest merged or closed PR of the job among the PRs of its branch, none
// while the branch has an open PR. A PR is the job's when it was opened after the job began, or when
// the job knows it (a job begun by an older version, which did not note when it began). An old PR of
// another branch with the same name is not.
func endedPullRequestOf(job models.JobData, pullRequests []clients.BranchPullRequest) clients.BranchPullRequest {
	if slices.ContainsFunc(pullRequests, func(pullRequest clients.BranchPullRequest) bool { return pullRequest.State == "open" }) {
		return clients.BranchPullRequest{}
	}
	for _, pullRequest := range pullRequests {
		jobs := !pullRequest.CreatedAt.Before(job.StartedAt.Truncate(time.Second)) ||
			slices.ContainsFunc(job.PullRequests, func(known models.JobPullRequest) bool { return known.Number == pullRequest.Number })
		if jobs && (pullRequest.State == "merged" || pullRequest.State == "closed") {
			return pullRequest
		}
	}
	return clients.BranchPullRequest{}
}

// branchForText is branch when it is a plain git name, and "another branch" otherwise.
func branchForText(branch string) string {
	if plainGitName(branch) {
		return branch
	}
	return "another branch"
}

func remoteBranchDeleted(err error) bool {
	return err != nil && strings.Contains(err.Error(), "remote branch deleted")
}

// lookupFailed says whether a lookup of PRs or merge requests failed in a way worth a warning. GitLab not asked
// for want of glab is not: the start warned once.
func lookupFailed(err error) bool {
	return err != nil && !errors.Is(err, usecases.ErrGitLabNotAsked)
}
