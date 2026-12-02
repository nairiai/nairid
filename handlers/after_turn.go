package handlers

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"nairid/clients"
	"nairid/core/log"
	"nairid/models"
	"nairid/usecases"
)

const workSavedText = "Work saved on branch %s. No PR is open."
const workSavedOnAnotherBranchText = "Work saved on another branch. No PR is open."
const couldNotSaveText = "Nairi could not save this work to GitHub: %s. It is still in the agent's folder. Mention the agent in this thread and ask it to push the work."

// saveWorkAndLookUpPR is the safety net and the PR lookup for a job that may change code: at the end of
// a turn, after a Stop, a timeout or a failed turn, and before the next turn. Work that is not on GitHub
// is saved to the branch the folder is on, GitHub is asked once for that branch's open PR, and the thread
// is told what happened. nairid opens no PR. Nothing here fails the turn. It reports whether work that is
// not on GitHub is still in the folder.
func (mh *MessageHandler) saveWorkAndLookUpPR(job models.JobData, processedMessageID, commitMessage string) (workLeft bool) {
	if !mh.appState.GetRepositoryContext().IsRepoMode {
		return false
	}
	if job.Mode == models.AgentModeAsk {
		mh.setAsideLookOnlyWork(job)
		return false
	}
	released := func() bool { return mh.turns.isReleased(job.JobID) }
	if released() {
		log.Info("🔁 Job %s went to another agent; nothing is saved for it", job.JobID)
		return true
	}
	saved, saveErr := mh.gitUseCase.SaveJobWork(job.WorktreePath, job.BranchName, commitMessage, released)
	if errors.Is(saveErr, usecases.ErrJobReleased) {
		log.Info("🔁 Job %s went to another agent before its work was pushed; nothing is pushed for it", job.JobID)
		return true
	}
	if saveErr != nil {
		log.Error("❌ Failed to save the work of job %s: %v", job.JobID, saveErr)
	}
	branch := cmp.Or(saved.Branch, job.BranchName)
	var pullRequest *clients.OpenPullRequest
	lookupErr := errors.New("the job has no branch")
	if branch != "" {
		pullRequest, lookupErr = mh.gitUseCase.OpenPullRequestOfBranch(job.WorktreePath, branch)
	}
	if lookupErr != nil {
		log.Warn("⚠️ Failed to look up the open PR of job %s: %v", job.JobID, lookupErr)
	}
	isNew := pullRequest != nil && !slices.ContainsFunc(job.PullRequests, func(known models.JobPullRequest) bool {
		return known.Number == pullRequest.Number
	}) && !pullRequest.CreatedAt.Before(job.StartedAt.Truncate(time.Second))

	if _, err := mh.appState.ChangeJob(job.JobID, func(stored *models.JobData) {
		stored.BranchName = branch
		stored.FolderBranch = saved.Branch
		stored.UnsavedWork = saveErr != nil
		if pullRequest != nil {
			stored.PullRequestID = pullRequest.ID()
			stored.PullRequests = models.WithPullRequest(stored.PullRequests, pullRequest.ID(), pullRequest.URL)
		}
	}); err != nil {
		log.Error("❌ Failed to store the saved work of job %s: %v", job.JobID, err)
	}

	if isNew {
		mh.sendGitActivity(&usecases.AutoCommitResult{JustCreatedPR: true, PullRequestLink: pullRequest.URL}, processedMessageID, job.JobID)
	}
	openPRURL := ""
	if pullRequest != nil {
		openPRURL = pullRequest.URL
	} else if lookupErr != nil {
		openPRURL = openPullRequestURL(&job)
	}
	switch {
	case saveErr != nil:
		mh.sendNotice(fmt.Sprintf(couldNotSaveText, oneLineReason(saveErr)), processedMessageID, job.JobID)
	case !saved.Pushed || isNew:
	case openPRURL != "":
		repositoryURL, err := mh.gitUseCase.RepositoryURL(job.WorktreePath)
		if err != nil {
			log.Warn("⚠️ Failed to read the repository's address for job %s: %v", job.JobID, err)
		}
		mh.sendGitActivity(&usecases.AutoCommitResult{CommitHash: saved.CommitHash, RepositoryURL: repositoryURL, PullRequestLink: openPRURL}, processedMessageID, job.JobID)
	default:
		mh.sendNotice(workSavedNotice(saved.Branch), processedMessageID, job.JobID)
	}
	return saveErr != nil
}

func (mh *MessageHandler) sendGitActivity(result *usecases.AutoCommitResult, processedMessageID, jobID string) {
	if err := mh.sendGitActivitySystemMessage(result, processedMessageID, jobID); err != nil {
		log.Error("❌ Failed to tell job %s about its PR: %v", jobID, err)
	}
}

func (mh *MessageHandler) sendNotice(text, processedMessageID, jobID string) {
	if err := mh.sendSystemMessage(text, processedMessageID, jobID); err != nil {
		log.Error("❌ Failed to tell job %s about its work: %v", jobID, err)
	}
}

var plainNameForText = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

func workSavedNotice(branch string) string {
	if !plainNameForText.MatchString(branch) {
		return workSavedOnAnotherBranchText
	}
	return fmt.Sprintf(workSavedText, branch)
}

// oneLineReason is the line of git's error that says why, without logins, and with nothing Slack reads
// as a mention or a link.
func oneLineReason(err error) string {
	lines := strings.Split(clients.RedactURLCredentials(err.Error()), "\n")
	reason := strings.TrimSpace(lines[0])
	for _, marker := range []string{"[rejected]", "[remote rejected]", "fatal:", "error:"} {
		if i := slices.IndexFunc(lines, func(line string) bool { return strings.Contains(line, marker) }); i >= 0 {
			reason = strings.TrimSpace(lines[i])
			break
		}
	}
	reason = strings.NewReplacer("<", "", ">", "").Replace(reason)
	if len(reason) > 300 {
		reason = reason[:300]
	}
	return strings.TrimRight(reason, ". ")
}

// keepWorkInJobFolder runs before a follow-up turn prepares the job's own folder. Work there that is
// not on GitHub is saved when the job's last turn did not end with everything on GitHub. Anything else
// is set aside with git stash, so it is never pushed and never lost. It reports false when the folder
// still holds files that could not be saved, so the turn leaves the folder as it is.
func (mh *MessageHandler) keepWorkInJobFolder(job models.JobData, processedMessageID string) bool {
	work, err := mh.gitUseCase.FolderWork(job.WorktreePath)
	if err != nil {
		log.Warn("⚠️ Failed to read the work in the folder of job %s: %v", job.JobID, err)
		return true
	}
	if !work.Unsaved() {
		return true
	}
	if job.UnsavedWork && job.Mode != models.AgentModeAsk && !mh.turns.isReleased(job.JobID) {
		if mh.saveWorkAndLookUpPR(job, processedMessageID, usecases.SavedWorkCommitMessage) {
			left, err := mh.gitUseCase.FolderWork(job.WorktreePath)
			return err == nil && !left.Dirty
		}
		return true
	}
	if !work.Dirty {
		return true
	}
	if err := mh.gitUseCase.SetWorkAside(job.WorktreePath, usecases.SetAsideStashName(job.JobID)); err != nil {
		log.Error("❌ Failed to set aside the files in the folder of job %s: %v", job.JobID, err)
		return false
	}
	log.Info("📦 Set aside files in the folder of job %s that are no job's work to save", job.JobID)
	return true
}

// keepWorkInSharedClone runs before a turn changes the repository that all jobs share when the agent
// runs one job at a time. Work there that is not on GitHub is saved for the job whose last turn ended
// with it, and that job's thread is told. Files that cannot be saved are set aside with git stash under
// that job's name, and come back at its next turn. Files that are no job's work, or a look-only job's,
// are set aside too. An error means the repository could not be made safe to change.
func (mh *MessageHandler) keepWorkInSharedClone(turnJobID string) error {
	if !mh.appState.GetRepositoryContext().IsRepoMode {
		return nil
	}
	work, err := mh.gitUseCase.FolderWork("")
	if err != nil {
		return fmt.Errorf("failed to read the work in the repository: %w", err)
	}
	if !work.Unsaved() {
		return nil
	}
	owner := mh.ownerOfSharedCloneWork(work.Branch)
	if owner != nil && owner.Mode != models.AgentModeAsk && !mh.turns.isReleased(owner.JobID) {
		if !mh.saveWorkAndLookUpPR(*owner, owner.ProcessedMessageID, usecases.SavedWorkCommitMessage) {
			return nil
		}
		if left, err := mh.gitUseCase.FolderWork(""); err != nil || !left.Dirty {
			return err
		}
		return mh.gitUseCase.SetWorkAside("", usecases.JobWorkStashName(owner.JobID))
	}
	if !work.Dirty {
		return nil
	}
	log.Info("📦 Setting aside files in the repository that are no job's work to save")
	return mh.gitUseCase.SetWorkAside("", usecases.SetAsideStashName(turnJobID))
}

// ownerOfSharedCloneWork is the job of the shared repository whose last turn ended on branch with work
// that is not on GitHub.
func (mh *MessageHandler) ownerOfSharedCloneWork(branch string) *models.JobData {
	if branch == "" {
		return nil
	}
	var owner *models.JobData
	for _, job := range mh.appState.GetAllJobs() {
		if job.WorktreePath == "" && job.UnsavedWork && job.FolderBranch == branch &&
			(owner == nil || job.UpdatedAt.After(owner.UpdatedAt)) {
			found := job
			owner = &found
		}
	}
	return owner
}

// bringBackJobWork puts the job's files that an earlier turn set aside back into the shared repository.
// When they do not go back cleanly, they stay on the stash and the repository stays as it was.
func (mh *MessageHandler) bringBackJobWork(job models.JobData, processedMessageID string) {
	if job.Mode == models.AgentModeAsk || !mh.appState.GetRepositoryContext().IsRepoMode {
		return
	}
	found, err := mh.gitUseCase.BringWorkBack("", usecases.JobWorkStashName(job.JobID))
	if err == nil {
		if found {
			log.Info("📦 Brought back the files of job %s that could not be saved", job.JobID)
		}
		return
	}
	log.Error("❌ Failed to bring back the files of job %s: %v", job.JobID, err)
	if resetErr := mh.gitUseCase.GetGitClient().ResetHard(); resetErr != nil {
		log.Error("❌ Failed to reset the repository after that: %v", resetErr)
	}
	if cleanErr := mh.gitUseCase.GetGitClient().CleanUntracked(); cleanErr != nil {
		log.Error("❌ Failed to clean the repository after that: %v", cleanErr)
	}
	mh.sendNotice(fmt.Sprintf(couldNotSaveText, oneLineReason(err)), processedMessageID, job.JobID)
}

// saveBeforeJobEnds tries the save once more before a job ends and its folder may be removed. Files
// that still cannot be committed go onto the stash under the job's name, which outlives the folder.
// The shared repository of one job at a time is left to the next turn while another job runs there.
func (mh *MessageHandler) saveBeforeJobEnds(job models.JobData) {
	if !job.UnsavedWork || job.Mode == models.AgentModeAsk || !mh.appState.GetRepositoryContext().IsRepoMode {
		return
	}
	if job.WorktreePath == "" {
		work, err := mh.gitUseCase.FolderWork("")
		if err != nil || work.Branch == "" || work.Branch != job.FolderBranch || mh.turns.AnyRunning() {
			return
		}
	}
	if mh.saveWorkAndLookUpPR(job, job.ProcessedMessageID, usecases.SavedWorkCommitMessage) {
		mh.setAsideBeforeRemoval(job)
	}
}

// setAsideBeforeRemoval puts the files of a job folder that is about to be removed onto the stash,
// under the job's name.
func (mh *MessageHandler) setAsideBeforeRemoval(job models.JobData) {
	if job.WorktreePath == "" {
		return
	}
	work, err := mh.gitUseCase.FolderWork(job.WorktreePath)
	if err != nil || !work.Dirty {
		return
	}
	if err := mh.gitUseCase.SetWorkAside(job.WorktreePath, usecases.JobWorkStashName(job.JobID)); err != nil {
		log.Error("❌ Failed to set aside the files of job %s before its folder is removed: %v", job.JobID, err)
	}
}

// setAsideLookOnlyWork puts files a look-only turn left in the repository onto the stash. Nothing of
// a look-only job is committed or pushed.
func (mh *MessageHandler) setAsideLookOnlyWork(job models.JobData) {
	work, err := mh.gitUseCase.FolderWork(job.WorktreePath)
	if err != nil || !work.Dirty {
		return
	}
	if err := mh.gitUseCase.SetWorkAside(job.WorktreePath, usecases.SetAsideStashName(job.JobID)); err != nil {
		log.Error("❌ Failed to set aside the files of look-only job %s: %v", job.JobID, err)
	}
}

// workMayBeUnsaved is what a job's row says right after its turn, before the safety net ran.
func workMayBeUnsaved(mode models.AgentMode, repoContext *models.RepositoryContext) bool {
	return mode != models.AgentModeAsk && repoContext.IsRepoMode
}
