package handlers

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"nairid/clients"
	"nairid/core/log"
	"nairid/models"
	"nairid/services"
	"nairid/usecases"
)

// jobIdleTimeEnv sets how long a job may be inactive before nairid closes it and removes its worktree.
const jobIdleTimeEnv = "NAIRID_JOB_IDLE_TIME"

const (
	defaultJobIdleTime = 25 * time.Hour
	minJobIdleTime     = time.Minute
)

// JobIdleTime is how long a job stays open after its last turn. A later message still continues it.
func JobIdleTime() time.Duration {
	value := os.Getenv(jobIdleTimeEnv)
	if value == "" {
		return defaultJobIdleTime
	}
	idleTime, err := time.ParseDuration(value)
	if err != nil || idleTime < minJobIdleTime {
		log.Warn("⚠️ Ignoring %s=%q: use a duration of at least %s, such as 24h", jobIdleTimeEnv, value, minJobIdleTime)
		return defaultJobIdleTime
	}
	return idleTime
}

const (
	worktreeRebuiltNote = "FYI: this thread was inactive, so your previous worktree was removed and a new one was created. " +
		"You are on branch %s. " + goneWithTheFolder
	jobFolderRebuiltNote = "FYI: this thread was inactive, so your previous repository folders were removed and new ones were created. " +
		"Each is on a new branch from the default branch. Your earlier branches, which may still be on GitHub: %s. " + goneWithTheFolder
	branchGoneNote = "FYI: the branch of this thread is gone. You are on a new branch from the default branch, %s. " + goneWithTheFolder

	oldFolderKeptNote = "FYI: an earlier folder of this thread was broken. Its files are in %s for a day."

	goneWithTheFolder = "Uncommitted and gitignored files, installed dependencies and running processes from before may be gone. " +
		"Check the current state before you continue."

	sessionLostNote = "FYI: your saved session of this thread is gone, so this is a new session. " +
		"You may not see everything that was said and done before. Check the branch and any earlier messages, and ask if something important is missing."
)

// reopenIfEnded opens a job again that ended here, so its next message continues it.
func (mh *MessageHandler) reopenIfEnded(jobID string) bool {
	reopened, err := mh.appState.ReopenJob(jobID)
	if err != nil {
		log.Warn("⚠️ Failed to save that job %s is open again: %v", jobID, err)
	}
	if reopened {
		log.Info("🔁 Job %s had ended here and goes on", jobID)
	}
	return reopened
}

// waitForFolderRemoval lets a clean-up finish that chose a folder before its job was opened again. Later ones
// leave the job alone, so what is on disk after this stays.
func (mh *MessageHandler) waitForFolderRemoval() {
	if mh.gitUseCase != nil {
		mh.gitUseCase.WaitForOrphanRemoval()
	}
	if mh.jobFolders != nil {
		mh.jobFolders.WaitForRemoval()
	}
}

// rebuildWorkspace gives a job its folder and branch back when the clean-up removed them. It returns the note
// for the agent, "" when nothing was missing. job is updated, in the state too.
func (mh *MessageHandler) rebuildWorkspace(job *models.JobData) (string, error) {
	if !mh.appState.GetRepositoryContext().IsRepoMode || mh.jobWorkspaceExists(job) {
		return "", nil
	}
	if job.WorktreePath == "" {
		return mh.replaceGoneBranch(job)
	}
	branch, err := mh.gitUseCase.RebuildJobWorktree(job.WorktreePath, job.BranchName)
	if err != nil {
		return "", folderNotPrepared("failed to rebuild the job's worktree", fmt.Errorf("failed to rebuild the job's worktree: %w", err))
	}
	if err := mh.storeRebuilt(job, func(stored *models.JobData) { useBranch(stored, branch) }); err != nil {
		return "", err
	}
	return worktreeRebuiltNote, nil
}

// replaceGoneBranch is rebuildWorkspace in the one clone all jobs share. A branch that is only on GitHub needs
// nothing here: SwitchToJobBranch fetches it.
func (mh *MessageHandler) replaceGoneBranch(job *models.JobData) (string, error) {
	gone, err := mh.gitUseCase.BranchIsGone(job.BranchName)
	if err != nil {
		return "", folderNotPrepared("failed to look for the job's branch", fmt.Errorf("failed to look for the job's branch: %w", err))
	}
	if !gone {
		return "", nil
	}
	if err := mh.keepWorkInSharedClone(); err != nil {
		return "", err
	}
	branch, err := mh.gitUseCase.PrepareForNewConversation("")
	if err != nil {
		return "", folderNotPrepared("failed to make the job a new branch", fmt.Errorf("failed to make the job a new branch: %w", err))
	}
	if err := mh.storeRebuilt(job, func(stored *models.JobData) { useBranch(stored, branch) }); err != nil {
		return "", err
	}
	return branchGoneNote, nil
}

// useBranch also forgets the open PR when the branch is another one, as startFreshBranchIfPRIsDone does.
func useBranch(job *models.JobData, branch string) {
	if job.BranchName != branch {
		job.BranchName, job.PullRequestID = branch, ""
	}
	job.UnsavedWork, job.FilesPutAway = false, false
}

func (mh *MessageHandler) storeRebuilt(job *models.JobData, change func(stored *models.JobData)) error {
	change(job)
	if _, err := mh.appState.ChangeJob(job.JobID, change); err != nil {
		return fmt.Errorf("failed to store the job's new folder: %w", err)
	}
	return nil
}

// rebuildJobFolder is rebuildWorkspace for a job with a folder per repo, whose folder was removed. rebuilt is
// false when part of the folder is still there, so the job cannot go on.
func (mh *MessageHandler) rebuildJobFolder(payload models.UserMessagePayload, job *models.JobData) (note string, rebuilt bool, err error) {
	if mh.jobFolders == nil || job.WorktreePath == "" {
		return "", false, nil
	}
	if _, err := os.Lstat(job.WorktreePath); !errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	folder, repos, done, err := mh.jobFolders.MakeJobFolder(job.JobID)
	if err != nil {
		log.Warn("⏸️ Job %s cannot get its job folder back yet: %v", job.JobID, err)
		waits, gaveUp := reposBeingClonedText, reposNotReadyText
		if errors.Is(err, usecases.ErrDiskAlmostFull) {
			waits, gaveUp = diskFullWaitsText, diskFullGaveUpNotice()
		}
		start := models.StartConversationPayload{JobID: payload.JobID, ProcessedMessageID: payload.ProcessedMessageID}
		return "", false, mh.holdJobStart(start, waits, gaveUp, errors.Is(err, usecases.ErrReposNotCloned))
	}
	defer done()
	mh.forgetHeldStart(payload.ProcessedMessageID)

	oldBranches := make([]string, 0, len(job.Repos))
	for _, repo := range job.Repos {
		oldBranches = append(oldBranches, fmt.Sprintf("%s in %s", branchForText(repo.BranchName), repoInText(repo.Repo)))
	}
	if err := mh.storeRebuilt(job, func(stored *models.JobData) {
		stored.BranchName, stored.WorktreePath, stored.Repos = repos[0].BranchName, folder, reposForTurn(repos)
		stored.PullRequestID, stored.UnsavedWork, stored.FilesPutAway = "", false, false
	}); err != nil {
		return "", false, err
	}
	return fmt.Sprintf(jobFolderRebuiltNote, strings.Join(oldBranches, ", ")), true, nil
}

// oldFoldersNote tells the agent about folders a rebuild moved aside, on every turn while they are kept.
func oldFoldersNote(worktreePath string) string {
	if worktreePath == "" {
		return ""
	}
	folders := usecases.OldFolders(worktreePath)
	if len(folders) == 0 {
		return ""
	}
	return fmt.Sprintf(oldFolderKeptNote, strings.Join(folders, " and "))
}

// noteOnBranch names the branch the turn runs on, known only once the turn's folder is ready.
func noteOnBranch(note, branch string) string {
	return strings.Replace(note, "%s", branchForText(branch), 1)
}

// newSessionPrompts is what a job's turn gets when its saved session is gone: the prompts of a first turn, and
// a note that says so. It also returns whether the new session begins with the rules in its system prompt.
func (mh *MessageHandler) newSessionPrompts(
	job *models.JobData, message, rules, outboundDir string,
) (prompt, systemPrompt string, sessionHasRules bool) {
	systemPrompt = mh.systemPromptForNewSession(job.SystemPrompt, job.WorktreePath, job.Repos, outboundDir)
	sessionHasRules = rulesInNewSessionPrompt(mh.claudeService.AgentName(), rules)
	prompt, systemPrompt = withTurnRules(message, systemPrompt, rules, sessionHasRules)
	return services.WithInstructions(sessionLostNote, prompt), systemPrompt, sessionHasRules
}

// systemPromptForNewSession builds on the backend's instructions, or on nairid's own when it sent none.
func (mh *MessageHandler) systemPromptForNewSession(
	fromBackend, worktreePath string, repos []models.JobRepo, outboundDir string,
) string {
	repoContext := mh.appState.GetRepositoryContext()
	if fromBackend == "" {
		return AppendOutboundAttachmentInstructions(GetClaudeSystemPrompt(repoContext, worktreePath, repos), outboundDir)
	}
	return AppendOutboundAttachmentInstructions(
		AppendRepoContext(withoutOldNoCommitsLine(fromBackend), repoContext, worktreePath, repos), outboundDir)
}

// withoutSteering is for a turn's second CLI run: the first one closed the way in, so later messages wait.
func withoutSteering(ctx context.Context) context.Context { return clients.WithSteering(ctx, nil) }

// turnGoesOn says whether a failed CLI run may be followed by another one in the same turn.
func turnGoesOn(ctx context.Context) bool { return ctx.Err() == nil && !IsShuttingDown() }
