package handlers

import (
	"fmt"
	"strings"

	"nairid/core/log"
	"nairid/models"
)

// startFreshBranchIfPRIsDone runs before a follow-up turn of a job that may change code, once its folder
// is ready. GitHub is asked once for the PR of the job's branch. When that PR was merged or closed, or
// the branch was deleted on GitHub, the folder moves to a fresh branch from the default branch, and the
// PR is no longer the job's open PR. The old branch keeps all its commits. It returns the note for the
// agent, "" when nothing moved. On any failure the turn runs on the old branch.
func (mh *MessageHandler) startFreshBranchIfPRIsDone(job *models.JobData, branchDeleted bool) string {
	if job.Mode == models.AgentModeAsk {
		return ""
	}
	pullRequest, err := mh.gitUseCase.PullRequestOfBranch(job.WorktreePath, job.BranchName)
	if err != nil {
		log.Warn("⚠️ Failed to look up the PR of job %s: %v", job.JobID, err)
	}
	ended := err == nil && (pullRequest.State == "merged" || pullRequest.State == "closed")
	if !ended && !branchDeleted {
		return ""
	}
	oldBranch := job.BranchName
	newBranch, err := mh.gitUseCase.StartFreshBranch(job.WorktreePath)
	if err != nil {
		log.Warn("⚠️ Job %s stays on branch %s: %v", job.JobID, oldBranch, err)
		return ""
	}
	log.Info("🌿 Job %s moved from branch %s to the fresh branch %s", job.JobID, oldBranch, newBranch)
	job.BranchName, job.PullRequestID = newBranch, ""
	if ended {
		return fmt.Sprintf(pullRequestEndedNote, pullRequest.Number, pullRequest.State, branchForText(oldBranch))
	}
	return fmt.Sprintf(branchDeletedNote, branchForText(oldBranch))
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
