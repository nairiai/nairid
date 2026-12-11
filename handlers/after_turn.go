package handlers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"nairid/clients"
	"nairid/core/log"
	"nairid/models"
	"nairid/usecases"
)

const workSavedText = "Work saved on %s. No PR is open."
const workSavedUncheckedText = "Work saved on %s." // GitHub did not answer which PR the branch has
const secureModeText = "This agent runs in secure mode, so it cannot push or open PRs by itself. How to allow it: %s"
const couldNotSaveText = "Nairi could not save this work to GitHub: %s. It is still in the agent's folder. Mention the agent in this thread and ask it to push the work."

// secureModeDocsURL is the help page on letting an agent in secure mode push and open PRs.
const secureModeDocsURL = "https://nairi.ai/docs/help/secure-mode-pull-requests"

const turnWaitsText = "Nairi cannot start this turn: the agent's folder holds files of another job that could not be moved aside. %s"

const pullNotUndoneText = "Nairi cannot start this turn: the agent's folder could not be brought up to date with GitHub, and that could not be undone. %s"

// The person can reach the agent's folder only on their own machine. Nairi runs a hosted agent (managed mode).
const (
	askAdminAboutFolderText = "Ask your admin to check the agent's folder."
	contactSupportText      = "Contact Nairi support."
)

func folderHelpText() string {
	if clients.AgentExecUser() != "" {
		return contactSupportText
	}
	return askAdminAboutFolderText
}

func turnWaitsNotice() string     { return fmt.Sprintf(turnWaitsText, folderHelpText()) }
func pullNotUndoneNotice() string { return fmt.Sprintf(pullNotUndoneText, folderHelpText()) }

// pullConflictNote tells the agent, once, why its turn starts on a new branch. It is not posted.
const pullConflictNote = "The old branch got new commits on GitHub that conflict with your work, so your work, with all its commits and files, moved to a fresh branch. You are on a fresh branch. The old branch was %s. Its PR, if it has one, does not get these commits."

// tellPullNotUndone tells the thread once per job that its turns wait for a folder in the middle of a
// pull nairid could not undo. Its messages come again until the folder is fixed.
func (mh *MessageHandler) tellPullNotUndone(jobID, processedMessageID string) {
	if _, told := mh.pullNotUndoneTold.LoadOrStore(jobID, true); told {
		return
	}
	mh.sendNotice(pullNotUndoneNotice(), processedMessageID, jobID)
}

// tellTurnWaits tells the thread once per message that its turn waits for a folder nairid could not
// make safe. The message comes again until the folder is fixed.
func (mh *MessageHandler) tellTurnWaits(jobID, processedMessageID string) {
	if _, told := mh.waitingTold.LoadOrStore(processedMessageID, true); told {
		return
	}
	mh.sendNotice(turnWaitsNotice(), processedMessageID, jobID)
}

// errFolderNotSafe: work of another job, or a person's files, could not be moved out of the folder,
// so the turn does not run there now. The message stays unanswered and comes again.
var errFolderNotSafe = errors.New("the folder holds work that could not be set aside")

// saveWorkAndLookUpPR is the safety net and the PR lookup for a job that may change code: at the end of
// a turn, after a Stop, a timeout or a failed turn, and before the next turn. Work that is not on GitHub
// is saved to the branch the folder is on, GitHub is asked once for that branch's open PR, and the thread
// is told what happened. nairid opens no PR. Nothing here fails the turn. It reports whether work that is
// not on GitHub is still in the folder.
func (mh *MessageHandler) saveWorkAndLookUpPR(job models.JobData, processedMessageID, commitMessage string) (workLeft bool) {
	return mh.saveWork(context.Background(), job, processedMessageID, commitMessage, true)
}

// retrySave tries once more to save work whose turn already told its thread that it could not be
// saved. A failure again is not told again, so a turn that waits and comes back does not repeat it.
func (mh *MessageHandler) retrySave(job models.JobData) (workLeft bool) {
	return mh.saveWork(context.Background(), job, job.ProcessedMessageID, usecases.SavedWorkCommitMessage, false)
}

func (mh *MessageHandler) saveWork(ctx context.Context, job models.JobData, processedMessageID, commitMessage string, tellFailure bool) (workLeft bool) {
	if !mh.appState.GetRepositoryContext().IsRepoMode {
		return false
	}
	if usesJobFolder(&job) {
		return mh.saveJobFolderWork(ctx, job, processedMessageID, commitMessage, tellFailure)
	}
	if job.Mode == models.AgentModeAsk {
		mh.warnAboutLookOnlyChanges(job, processedMessageID)
		mh.setAsideLookOnlyWork(job)
		return false
	}
	released := func() bool { return mh.turns.isReleased(job.JobID) }
	if released() {
		log.Info("🔁 Job %s went to another agent; nothing is saved for it", job.JobID)
		return true
	}
	saved, saveErr := mh.gitUseCase.SaveJobWorkWithin(ctx, job.WorktreePath, job.BranchName, commitMessage, released)
	if errors.Is(saveErr, usecases.ErrJobReleased) {
		log.Info("🔁 Job %s went to another agent before its work was pushed; nothing is pushed for it", job.JobID)
		return true
	}
	if saved.Pushed && saved.Branch != job.BranchName {
		// Stored before the PR lookup, so a stop during that GitHub call does not lose the pushed branch.
		if _, err := mh.appState.ChangeJob(job.JobID, func(stored *models.JobData) { stored.BranchName = saved.Branch }); err != nil {
			log.Error("❌ Failed to store branch %s of job %s: %v", saved.Branch, job.JobID, err)
		}
	}
	filesPutAway := !saved.FilesLeft
	if saveErr != nil {
		log.Error("❌ Failed to save the work of job %s: %v", job.JobID, saveErr)
		// A job folder that cannot be read is not pulled, so its files can stay where the thread is told
		// they are. In the shared clone they are set aside, as another job's turn resets it.
		if saved.FilesLeft && (job.WorktreePath == "" || !errors.Is(saveErr, usecases.ErrFolderNotRead)) {
			filesPutAway = mh.setAsideJobFiles(job)
		}
	}
	var pullRequest *clients.OpenPullRequest
	lookupErr := errors.New("the job has no branch")
	if saved.Branch != "" {
		pullRequest, lookupErr = mh.gitUseCase.OpenPullRequestOfBranchOn(ctx, job.WorktreePath, mh.gitUseCase.HomeRepo(), saved.Branch)
	}
	if lookupFailed(lookupErr) {
		log.Warn("⚠️ Failed to look up the open PR of job %s: %v", job.JobID, lookupErr)
	}
	branch := saved.Branch
	if saveErr == nil && !saved.Pushed && pullRequest == nil {
		branch = job.BranchName
	}
	branch = cmp.Or(branch, job.BranchName)
	isNew := pullRequest != nil && !slices.ContainsFunc(job.PullRequests, func(known models.JobPullRequest) bool {
		return known.Number == pullRequest.Number
	}) && !pullRequest.CreatedAt.Before(job.StartedAt.Truncate(time.Second))
	openPRURL := ""
	if pullRequest != nil {
		openPRURL = pullRequest.URL
	} else if lookupErr != nil {
		openPRURL = openPullRequestURL(&job)
	}
	workSavedWithoutPR := saveErr == nil && saved.Pushed && !isNew && openPRURL == ""
	tellSecureMode := workSavedWithoutPR && mh.secureMode && !job.SecureModeTold
	agentPushedWithoutPR := saveErr == nil && !saved.Pushed && lookupErr == nil && pullRequest == nil &&
		len(job.PullRequests) == 0 && saved.Branch == job.BranchName && job.WorkSavedTold != saved.Branch &&
		mh.agentPushedTheJobBranchWithoutAnyPR(ctx, job, mh.gitUseCase.HomeRepo())

	if _, err := mh.appState.ChangeJob(job.JobID, func(stored *models.JobData) {
		stored.BranchName = branch
		stored.UnsavedWork = saveErr != nil
		stored.FilesPutAway = saveErr != nil && filesPutAway
		stored.SecureModeTold = stored.SecureModeTold || tellSecureMode
		if workSavedWithoutPR || agentPushedWithoutPR {
			stored.WorkSavedTold = saved.Branch
		}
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
	switch {
	case saveErr != nil:
		if tellFailure {
			mh.sendNotice(couldNotSaveNotice(saveErr), processedMessageID, job.JobID)
		}
	case agentPushedWithoutPR:
		mh.sendNotice(workSavedNotice(saved.Branch, true, false), processedMessageID, job.JobID)
	case !saved.Pushed || isNew:
	case openPRURL != "":
		repositoryURL, err := mh.gitUseCase.RepositoryURL(job.WorktreePath)
		if err != nil {
			log.Warn("⚠️ Failed to read the repository's address for job %s: %v", job.JobID, err)
		}
		mh.sendGitActivity(&usecases.AutoCommitResult{CommitHash: saved.CommitHash, RepositoryURL: repositoryURL, PullRequestLink: openPRURL}, processedMessageID, job.JobID)
	default:
		mh.sendNotice(workSavedNotice(saved.Branch, lookupErr == nil, tellSecureMode), processedMessageID, job.JobID)
	}
	return saveErr != nil
}

// agentPushedTheJobBranchWithoutAnyPR checks on GitHub, or on GitLab for a repo at an address there, just before
// the thread is told, that the job's branch is there with all of the folder's work and has never had a PR. When
// it cannot be asked in time, the thread is told nothing.
func (mh *MessageHandler) agentPushedTheJobBranchWithoutAnyPR(ctx context.Context, job models.JobData, address clients.RepoAddress) bool {
	ctx, cancel := context.WithTimeout(ctx, clients.PullRequestLookupTimeout)
	defer cancel()
	pushed, err := mh.gitUseCase.JobBranchPushedWithoutAnyPR(ctx, job.WorktreePath, address, job.BranchName, job.StartedAt)
	if lookupFailed(err) {
		log.Warn("⚠️ Failed to check branch %s of job %s on %s, so its thread is not told the work is there: %v", job.BranchName, job.JobID, hostNameOf(address), err)
	}
	return pushed
}

func hostNameOf(address clients.RepoAddress) string {
	if address.Kind == clients.RepoKindGitLab {
		return "GitLab"
	}
	return "GitHub"
}

func (mh *MessageHandler) sendGitActivity(result *usecases.AutoCommitResult, processedMessageID, jobID string) {
	mh.turns.noteToldAboutWork(jobID)
	if err := mh.sendGitActivitySystemMessage(result, processedMessageID, jobID); err != nil {
		log.Error("❌ Failed to tell job %s about its PR: %v", jobID, err)
	}
}

func (mh *MessageHandler) sendNotice(text, processedMessageID, jobID string) {
	mh.turns.noteToldAboutWork(jobID)
	if err := mh.sendSystemMessage(text, processedMessageID, jobID); err != nil {
		log.Error("❌ Failed to tell job %s about its work: %v", jobID, err)
	}
}

// setAsideJobFiles moves the job's files that could not be committed out of its folder, under its id,
// so files found there later are not taken for the job's. They come back at its next turn.
func (mh *MessageHandler) setAsideJobFiles(job models.JobData) bool {
	if _, err := mh.gitUseCase.SetWorkAside(job.WorktreePath, job.JobID); err != nil {
		log.Error("❌ Failed to set aside the files of job %s that could not be saved: %v", job.JobID, err)
		return false
	}
	log.Info("📦 Set aside the files of job %s that could not be saved; they come back at its next turn", job.JobID)
	return true
}

// textSafeBranch keeps only the characters of a plain git name, so a branch name in a thread is never
// a mention, a link or formatting.
func textSafeBranch(branch string) string {
	return strings.Map(func(r rune) rune {
		if r < 128 && (r == '.' || r == '_' || r == '/' || r == '-' || unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return r
		}
		return -1
	}, branch)
}

// workSavedNotice says "No PR is open." only when noPRKnown: GitHub answered that the branch has no open PR,
// or nairid just made the branch.
func workSavedNotice(branch string, noPRKnown, tellSecureMode bool) string {
	format := workSavedUncheckedText
	if noPRKnown {
		format = workSavedText
	}
	text := fmt.Sprintf(format, branchPhrase(branch))
	if tellSecureMode {
		text += " " + fmt.Sprintf(secureModeText, secureModeDocsURL)
	}
	return text
}

// couldNotSaveNotice says why in words nairid chose. Git's own output goes to the log only.
func couldNotSaveNotice(err error) string {
	reason := "git failed"
	for _, known := range []error{usecases.ErrWorkNotStaged, usecases.ErrCommitRefused, usecases.ErrPushRefused} {
		if errors.Is(err, known) {
			reason = known.Error()
		}
	}
	return fmt.Sprintf(couldNotSaveText, reason)
}

// keepWorkInJobFolder runs before a follow-up turn prepares the job's own folder. Work there that is
// not on GitHub is saved when the job's last turn did not end with everything on GitHub. Files that are
// not the job's, such as a file put there by hand, are set aside under nairid's own refs and never
// pushed. It reports true when the folder still holds the job's files that could not be saved, so the
// turn leaves the folder as it is, and errFolderNotSafe when files could not be set aside.
func (mh *MessageHandler) keepWorkInJobFolder(job models.JobData) (keepFolder bool, err error) {
	work, err := mh.gitUseCase.FolderWork(job.WorktreePath)
	if err != nil {
		log.Warn("⚠️ Failed to read the work in the folder of job %s; it stays as it is: %v", job.JobID, err)
		return true, nil
	}
	if work.Branch == "" {
		if work, err = mh.undoStoppedPull(job.WorktreePath, work); err != nil {
			return false, err
		}
	}
	if !work.Unsaved() {
		return false, nil
	}
	jobsWork := ownsFolderWork(job, work) && job.Mode != models.AgentModeAsk && !mh.turns.isReleased(job.JobID)
	if work.Dirty && (!jobsWork || job.FilesPutAway) {
		if _, err := mh.gitUseCase.SetWorkAside(job.WorktreePath, usecases.NoJob); err != nil {
			log.Error("❌ Failed to set aside the files in the folder of job %s: %v", job.JobID, err)
			return false, errFolderNotSafe
		}
		log.Info("📦 Set aside files in the folder of job %s that are no job's work to save", job.JobID)
	}
	if jobsWork && mh.retrySave(job) {
		left, err := mh.gitUseCase.FolderWork(job.WorktreePath)
		return err != nil || left.Dirty, nil
	}
	return false, nil
}

// undoStoppedPull runs before a turn on a folder that is on no branch, which a pull nairid could not
// undo leaves behind. Such a pull is undone now and the work read again. clients.ErrPullNotUndone means
// it still cannot be undone, and the folder is not touched, or that the folder could not be read after
// the undo. Either way the turn waits and git's text goes to the log only.
func (mh *MessageHandler) undoStoppedPull(dir string, work clients.FolderWork) (clients.FolderWork, error) {
	err := mh.gitUseCase.UndoStoppedPull(dir)
	if errors.Is(err, clients.ErrPullNotUndone) {
		return work, err
	}
	if err == nil {
		return work, nil
	}
	log.Info("↩️ Undid a pull that had stopped in %q", dir)
	again, readErr := mh.gitUseCase.FolderWork(dir)
	if readErr != nil {
		log.Error("❌ Failed to read the folder %q after undoing a stopped pull: %v", dir, readErr)
		return work, clients.ErrPullNotUndone
	}
	return again, nil
}

// moveWorkOffConflictingBranch runs when the pull of the job's branch stopped on a conflict with new
// commits on GitHub and was undone. The job keeps its commits on a new branch in its folder, stored as
// its branch right away, which the end-of-turn save pushes and names in the thread. The PR of the old
// branch is no longer the job's open PR; it stays known, so it never gets a second card. It returns the
// note for the agent, "" when the work could not move and the turn runs in the folder as it is.
func (mh *MessageHandler) moveWorkOffConflictingBranch(job *models.JobData) string {
	oldBranch := job.BranchName
	branch, err := mh.gitUseCase.MoveWorkOffConflictingBranch(job.WorktreePath)
	if err != nil {
		log.Error("❌ Failed to move the work of job %s off branch %s: %v", job.JobID, oldBranch, err)
		return ""
	}
	if _, err := mh.appState.ChangeJob(job.JobID, func(stored *models.JobData) {
		stored.BranchName, stored.PullRequestID = branch, ""
		stored.UnsavedWork = true
	}); err != nil {
		log.Error("❌ Failed to store branch %s of job %s: %v", branch, job.JobID, err)
	}
	job.BranchName, job.PullRequestID = branch, ""
	job.UnsavedWork = true
	return fmt.Sprintf(pullConflictNote, textSafeBranch(oldBranch))
}

// keepWorkInSharedClone runs before a turn changes the repository that all jobs share when the agent
// runs one job at a time. Work there that is not on GitHub is saved for the job that owns it, and that
// job's thread is told. The owner's files that cannot be saved are set aside under its id and come back
// at its next turn. Files that are no job's work are set aside too, and never pushed. errFolderNotSafe
// means files could not be set aside, so the turn must not run there now.
func (mh *MessageHandler) keepWorkInSharedClone() error {
	if !mh.appState.GetRepositoryContext().IsRepoMode {
		return nil
	}
	work, err := mh.gitUseCase.FolderWork("")
	if err != nil {
		log.Warn("⚠️ Failed to read the work in the repository: %v", err)
		return nil
	}
	if work.Branch == "" {
		if work, err = mh.undoStoppedPull("", work); err != nil {
			return err
		}
	}
	if !work.Unsaved() {
		return nil
	}
	owner := mh.ownerOfSharedClone()
	ownersWork := owner != nil && ownsFolderWork(*owner, work) && owner.Mode != models.AgentModeAsk && !mh.turns.isReleased(owner.JobID)
	if work.Dirty && (!ownersWork || owner.FilesPutAway) {
		log.Info("📦 Setting aside files in the repository that are no job's work to save")
		if _, err := mh.gitUseCase.SetWorkAside("", usecases.NoJob); err != nil {
			log.Error("❌ Failed to set aside files in the repository: %v", err)
			return errFolderNotSafe
		}
	}
	if !ownersWork || !mh.retrySave(*owner) {
		return nil
	}
	left, err := mh.gitUseCase.FolderWork("")
	if err != nil || !left.Dirty {
		return nil
	}
	if _, err := mh.gitUseCase.SetWorkAside("", owner.JobID); err != nil {
		log.Error("❌ Failed to set aside the files of job %s: %v", owner.JobID, err)
		return errFolderNotSafe
	}
	log.Info("📦 Set aside the files of job %s that could not be saved", owner.JobID)
	return nil
}

// ownerOfSharedClone is the job whose turn was the last in the repository that all jobs share, while
// that turn may have left work that is not on GitHub. That holds across a restart and an update. Two
// turns that began at the same time leave no owner.
func (mh *MessageHandler) ownerOfSharedClone() *models.JobData {
	var last *models.JobData
	tied := false
	for _, job := range mh.appState.GetAllJobs() {
		if job.WorktreePath != "" {
			continue
		}
		switch {
		case last == nil || job.TurnBeganAt().After(last.TurnBeganAt()):
			found := job
			last, tied = &found, false
		case job.TurnBeganAt().Equal(last.TurnBeganAt()):
			tied = true
		}
	}
	if last == nil || tied || !last.MayHoldUnsavedWork() {
		return nil
	}
	return last
}

// ownsFolderWork says whether the work in a job's folder is the job's to save. A job this version marked
// as maybe leaving work that is not on GitHub owns it. A turn 0.0.143 or earlier left in progress owns it only
// while the folder is on the job's own stored branch, a branch nairid made for the job: on any other
// branch, or on none, the work may be another job's or a person's.
func ownsFolderWork(job models.JobData, work clients.FolderWork) bool {
	if job.UnsavedWork {
		return true
	}
	return job.TurnCutShortOnAnOlderVersion() && work.Branch == job.BranchName && clients.IsJobBranchName(work.Branch)
}

// bringBackJobWork puts the job's files that an earlier turn set aside back into the shared repository.
// The job owns the repository's work from here on. Files that do not go back cleanly are saved on a new
// branch instead, and the thread is told where they are.
func (mh *MessageHandler) bringBackJobWork(job models.JobData, processedMessageID string) {
	if usesJobFolder(&job) || job.Mode == models.AgentModeAsk || !mh.appState.GetRepositoryContext().IsRepoMode {
		return
	}
	if _, err := mh.appState.ChangeJob(job.JobID, func(stored *models.JobData) {
		stored.LastTurnAt = time.Now()
		stored.UnsavedWork = true
		stored.FilesPutAway = false
	}); err != nil {
		log.Error("❌ Failed to store that job %s owns the repository's work: %v", job.JobID, err)
	}
	stuck, err := mh.gitUseCase.BringWorkBack(job.WorktreePath, job.JobID)
	if err != nil {
		log.Error("❌ Failed to bring back the files of job %s: %v", job.JobID, err)
	}
	for _, piece := range stuck {
		saved, err := mh.gitUseCase.SaveSetAsideOnNewBranch(job.WorktreePath, piece, job.BranchName, usecases.SavedWorkCommitMessage)
		if err != nil {
			log.Error("❌ Failed to save the set-aside files of job %s (%s); they stay set aside: %v", job.JobID, piece.Ref, err)
			continue
		}
		log.Info("📦 Files of job %s that did not go back cleanly are on branch %s", job.JobID, saved.Branch)
		mh.sendNotice(workSavedNotice(saved.Branch, true, false), processedMessageID, job.JobID)
	}
}

// saveBeforeJobEnds tries the save once more before a job ends and its folder may be removed, and stops
// its push and PR lookup once ctx ends. Files that still cannot be committed are set aside under the
// job's id, which outlives the folder, and with tellFailure the thread is told that the work could not be
// saved. A job laid out in a job folder goes through its own safety net.
func (mh *MessageHandler) saveBeforeJobEnds(ctx context.Context, job models.JobData, tellFailure bool) {
	if usesJobFolder(&job) {
		if mh.appState.GetRepositoryContext().IsRepoMode {
			mh.saveJobFolderBeforeItEnds(ctx, job, mh.sendNotice)
		}
		return
	}
	if mh.jobsWorkBeforeItEnds(job) && mh.saveWork(ctx, job, job.ProcessedMessageID, usecases.SavedWorkCommitMessage, tellFailure) {
		mh.setAsideBeforeRemoval(job, job.JobID)
	}
}

// keepBeforeJobEnds keeps on the agent the work of a job that ends with it not on GitHub: its commits on
// its branch and its files set aside under its id. The shared repository then leaves the job's branch for
// the default branch, so the next job there does not find that branch and save it as its own. While a turn
// runs there, the shared repository is the turn's and stays as it is.
func (mh *MessageHandler) keepBeforeJobEnds(job models.JobData) {
	if job.WorktreePath != "" {
		mh.setAsideBeforeRemoval(job, job.JobID)
		return
	}
	if mh.turns.AnyRunning() {
		log.Warn("⚠️ A turn runs in the shared repository; it stays as it is, on the branch of job %s", job.JobID)
		return
	}
	if _, err := mh.gitUseCase.SetWorkAside("", job.JobID); err != nil {
		log.Error("❌ Failed to set aside the files of job %s: %v", job.JobID, err)
		return
	}
	if err := mh.gitUseCase.LeaveForDefaultBranch(); err != nil {
		log.Error("❌ The shared repository stays on the branch of job %s: %v", job.JobID, err)
	}
}

// jobsWorkBeforeItEnds says whether the job's folder may hold work of the job to save before the job ends.
// The shared repository of one job at a time holds it only while this job owns its work and no turn runs.
// Files of a look-only job, and work the job does not own, in a job folder about to go are set aside as no
// job's, never pushed.
func (mh *MessageHandler) jobsWorkBeforeItEnds(job models.JobData) bool {
	if usesJobFolder(&job) || !mh.appState.GetRepositoryContext().IsRepoMode {
		return false
	}
	if job.Mode == models.AgentModeAsk {
		mh.setAsideBeforeRemoval(job, usecases.NoJob)
		return false
	}
	if !job.MayHoldUnsavedWork() {
		return false
	}
	if job.WorktreePath == "" {
		if owner := mh.ownerOfSharedClone(); owner == nil || owner.JobID != job.JobID || mh.turns.AnyRunning() {
			return false
		}
	}
	work, err := mh.gitUseCase.FolderWork(job.WorktreePath)
	if err != nil {
		return true
	}
	if !ownsFolderWork(job, work) {
		log.Info("📦 The folder of job %s is not on its own branch; its work is kept, not saved", job.JobID)
		mh.setAsideBeforeRemoval(job, usecases.NoJob)
		return false
	}
	if job.FilesPutAway && work.Dirty {
		if _, err := mh.gitUseCase.SetWorkAside(job.WorktreePath, usecases.NoJob); err != nil {
			log.Error("❌ Failed to set aside files that are not job %s's: %v", job.JobID, err)
			return false
		}
	}
	return true
}

// setAsideBeforeRemoval keeps what a job folder that is about to be removed holds and GitHub does not:
// its files set aside under owner, and commits on no branch under nairid's kept refs.
func (mh *MessageHandler) setAsideBeforeRemoval(job models.JobData, owner string) {
	if usesJobFolder(&job) || job.WorktreePath == "" {
		return
	}
	work, err := mh.gitUseCase.FolderWork(job.WorktreePath)
	if err != nil {
		return
	}
	if work.Dirty {
		if _, err := mh.gitUseCase.SetWorkAside(job.WorktreePath, owner); err != nil {
			log.Error("❌ Failed to set aside the files of job %s before its folder is removed: %v", job.JobID, err)
		}
		return
	}
	if work.Branch == "" && work.Unpushed {
		if err := mh.gitUseCase.KeepCommitsOnNoBranch(job.WorktreePath); err != nil {
			log.Error("❌ Failed to keep the commits of job %s that are on no branch before its folder is removed: %v", job.JobID, err)
		}
	}
}

// setAsideLookOnlyWork sets aside files a look-only turn left. Nothing of a look-only job is committed
// or pushed.
func (mh *MessageHandler) setAsideLookOnlyWork(job models.JobData) {
	work, err := mh.gitUseCase.FolderWork(job.WorktreePath)
	if err != nil || !work.Dirty {
		return
	}
	if _, err := mh.gitUseCase.SetWorkAside(job.WorktreePath, usecases.NoJob); err != nil {
		log.Error("❌ Failed to set aside the files of look-only job %s: %v", job.JobID, err)
	}
}

// workMayBeUnsaved is what a job's row says right after its turn, before the safety net ran.
func workMayBeUnsaved(mode models.AgentMode, repoContext *models.RepositoryContext) bool {
	return mode != models.AgentModeAsk && repoContext.IsRepoMode
}
