package handlers

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"nairid/core/log"
	"nairid/models"
	"nairid/usecases"
)

const oneRepoJobEndsText = "This job ended: the agent's repository changed, or the job's folder is gone. Send your message again to start a new job."

// oneRepoJobCanGoOn says whether the agent still works where a job that is not laid out in a job folder began:
// in a repository or in none, and with several jobs at a time in the repository the job's worktree is of. A job
// goes on when git cannot tell. With one job at a time, the switch to the job's branch tells.
func (mh *MessageHandler) oneRepoJobCanGoOn(job *models.JobData) bool {
	if usesJobFolder(job) {
		return true
	}
	if job.ClaudeSessionID == "" {
		return !mh.folderOfAnotherRepoIsInTheWay(job)
	}
	repoMode := mh.appState.GetRepositoryContext().IsRepoMode
	if beganInRepo := job.BranchName != ""; beganInRepo != repoMode {
		return false
	}
	if !repoMode || job.WorktreePath == "" {
		return true
	}
	exists, err := mh.gitUseCase.HasWorktree(job.WorktreePath)
	return err != nil || exists
}

// folderOfAnotherRepoIsInTheWay says whether a job that starts over cannot get its worktree: the folder it
// would be made in is still there, and it is of a repository this agent no longer works in.
func (mh *MessageHandler) folderOfAnotherRepoIsInTheWay(job *models.JobData) bool {
	if job.WorktreePath == "" || !mh.appState.GetRepositoryContext().IsRepoMode || !mh.gitUseCase.ShouldUseWorktrees() {
		return false
	}
	if _, err := os.Lstat(job.WorktreePath); err != nil {
		return false
	}
	exists, err := mh.gitUseCase.HasWorktree(job.WorktreePath)
	return err == nil && !exists
}

func (mh *MessageHandler) endOneRepoJob(job models.JobData, processedMessageID string) error {
	log.Warn("⚠️ Job %s cannot go on, this agent no longer works where the job began; ending it", job.JobID)
	job.ProcessedMessageID = processedMessageID
	if mh.turns.isReleased(job.JobID) {
		return nil
	}
	mh.keepWorkOfEndingOneRepoJob(context.Background(), job, mh.sendNotice)
	return mh.endJob(job.JobID, oneRepoJobEndsText)
}

// keepWorkOfEndingOneRepoJob runs before a job with its own folder ends because the agent no longer works in
// its repository: a later start removes that folder. Work that is not on GitHub is pushed to the job's own
// repository. What cannot be pushed stays in that repository's clone, and the thread is told.
func (mh *MessageHandler) keepWorkOfEndingOneRepoJob(ctx context.Context, job models.JobData, post threadPoster) {
	if usesJobFolder(&job) || job.WorktreePath == "" {
		return
	}
	if _, err := os.Lstat(job.WorktreePath); errors.Is(err, fs.ErrNotExist) {
		return
	}
	left := false
	if mh.appState.GetRepositoryContext().IsRepoMode {
		left = mh.jobsWorkBeforeItEnds(job) &&
			mh.saveWork(ctx, job, job.ProcessedMessageID, usecases.SavedWorkCommitMessage, false)
	} else if job.Mode != models.AgentModeAsk && job.MayHoldUnsavedWork() {
		work, err := mh.gitUseCase.FolderWork(job.WorktreePath)
		left = err != nil || work.Unsaved()
	}
	if !left || mh.turns.isReleased(job.JobID) {
		return
	}
	mh.setAsideBeforeRemoval(job, job.JobID)
	log.Warn("⚠️ Job %s ends with work that is not on GitHub; it stays in its repository's clone", job.JobID)
	post(fmt.Sprintf(jobEndedUnsavedText, branchPhrase(job.BranchName)), job.ProcessedMessageID, job.JobID)
}
