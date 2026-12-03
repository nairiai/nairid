package handlers

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"nairid/clients"
	"nairid/core/log"
	"nairid/models"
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
	pullRequests, err := mh.gitUseCase.PullRequestsOfBranch(job.WorktreePath, job.BranchName)
	if err != nil {
		log.Warn("⚠️ Failed to look up the PRs of job %s: %v", job.JobID, err)
	}
	ended := endedPullRequestOf(*job, pullRequests)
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
	if ended.Number > 0 {
		return fmt.Sprintf(pullRequestEndedNote, ended.Number, ended.State, branchForText(oldBranch))
	}
	return fmt.Sprintf(branchDeletedNote, branchForText(oldBranch))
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
	if branch != "" && textSafeBranch(branch) == branch {
		return branch
	}
	return "another branch"
}

func remoteBranchDeleted(err error) bool {
	return err != nil && strings.Contains(err.Error(), "remote branch deleted")
}
