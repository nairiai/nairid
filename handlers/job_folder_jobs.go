package handlers

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"nairid/clients"
	"nairid/core/log"
	"nairid/models"
	"nairid/usecases"
)

// The texts a thread gets when a job of an agent with two or more repos cannot start or go on.
const (
	diskFullWaitsText      = "This server is almost full, so the job cannot start yet. Nairi will try again."
	diskFullGaveUpText     = "This server is still full, so the job did not start. %s, then send your message again."
	reposBeingClonedText   = "This agent is still getting its repositories ready, so the job cannot start yet. Nairi will try again."
	reposNotReadyText      = "This agent could not get all its repositories ready, so the job did not start. Check the agent's repositories, then send your message again."
	jobFolderJobEndsText   = "This job ended: its repository folders are no longer all on this agent. Send your message again to start a new job."
	jobFolderRuleLine      = "This job has more than one repository, each in its own folder: %s. Work inside these folders, and run git in the folder of the repository you change. Files outside them are not saved. Open one pull request for each repository you change.\n"
	jobStartHoldLimit      = 55 * time.Minute
	jobStartHoldForgetTime = 2 * time.Hour
)

// diskFullGaveUpNotice says what the person can do about a full disk: free space on their own machine, or ask
// Nairi when Nairi runs the agent (managed mode).
func diskFullGaveUpNotice() string {
	if clients.AgentExecUser() != "" {
		return fmt.Sprintf(diskFullGaveUpText, "Contact Nairi support")
	}
	return fmt.Sprintf(diskFullGaveUpText, "Free some space")
}

// errJobStartWaits: the job's folder cannot be made yet. The message stays unanswered and comes again.
var errJobStartWaits = errors.New("the job folder cannot be made yet")

// JobFolderMaker makes the job folders of an agent with two or more repos.
type JobFolderMaker interface {
	MakeJobFolder(jobID string) (string, []models.JobRepo, func(), error)
	HasRepos(jobRepos []models.JobRepo) bool
	StartFreshBranch(repo models.JobRepo, pullRequest clients.BranchPullRequest) (string, error)
}

// SetJobFolders gives every new job of an agent with two or more repos a job folder. Call it before the first
// message.
func (mh *MessageHandler) SetJobFolders(jobFolders JobFolderMaker) {
	mh.jobFolders = jobFolders
}

// usesJobFolder says whether a job is laid out in a job folder, one worktree per repo.
func usesJobFolder(job *models.JobData) bool {
	return job != nil && len(job.Repos) >= 2
}

// startsInJobFolder says whether a start gets a job folder: a job laid out in one, or a job of an agent with two
// or more repos that was never saved. A saved job laid out as one repo keeps its layout, also one stopped before
// its session, which has none.
func (mh *MessageHandler) startsInJobFolder(previous *models.JobData) bool {
	return usesJobFolder(previous) || mh.jobFolders != nil && previous == nil
}

type jobFolderStart struct {
	branchName string
	folder     string
	repos      []models.JobRepo
	done       func()
}

// startInJobFolder gives a start its job folder: the folder the job already has, or a new one. It returns nil
// when the turn does not run: the job ended, or the message waits or gave up, as the error says.
func (mh *MessageHandler) startInJobFolder(payload models.StartConversationPayload, previous *models.JobData) (*jobFolderStart, error) {
	if usesJobFolder(previous) {
		if !mh.jobFolderCanGoOn(previous) {
			return nil, mh.endJobFolderJob(previous.JobID)
		}
		return &jobFolderStart{previous.BranchName, previous.WorktreePath, reposForTurn(previous.Repos), func() {}}, nil
	}
	if mh.onNewJob != nil {
		mh.onNewJob()
	}
	folder, repos, done, err := mh.jobFolders.MakeJobFolder(payload.JobID)
	switch {
	case errors.Is(err, usecases.ErrDiskAlmostFull):
		return nil, mh.holdJobStart(payload, diskFullWaitsText, diskFullGaveUpNotice(), false)
	case errors.Is(err, usecases.ErrReposBeingCloned):
		return nil, mh.holdJobStart(payload, reposBeingClonedText, reposNotReadyText, false)
	case errors.Is(err, usecases.ErrReposNotCloned):
		return nil, mh.holdJobStart(payload, reposBeingClonedText, reposNotReadyText, true)
	case err != nil:
		// A folder kept from a start that did not finish, or git failing: the thread is told no path.
		log.Warn("⏸️ Job %s cannot get its job folder yet: %v", payload.JobID, err)
		return nil, mh.holdJobStart(payload, reposBeingClonedText, reposNotReadyText, false)
	}
	mh.forgetHeldStart(payload.ProcessedMessageID)
	return &jobFolderStart{repos[0].BranchName, folder, repos, done}, nil
}

// jobFolderCanGoOn says whether the agent still has every repo of the job, each folder still a worktree.
func (mh *MessageHandler) jobFolderCanGoOn(job *models.JobData) bool {
	return mh.jobFolders != nil && mh.jobFolders.HasRepos(job.Repos) && usecases.JobReposExist(job.Repos)
}

// endJobFolderJob ends a job that cannot go on, with one message in its thread. Its work that is not on GitHub
// is saved first. Its folder stays: the clean-up removes it once all its work is on GitHub.
func (mh *MessageHandler) endJobFolderJob(jobID string) error {
	log.Warn("⚠️ Job %s cannot go on, this agent no longer has all its repo folders; ending it", jobID)
	if job, exists := mh.appState.GetJobData(jobID); exists && usesJobFolder(job) && mh.appState.GetRepositoryContext().IsRepoMode {
		mh.saveJobFolderBeforeItEnds(context.Background(), *job, mh.sendNotice)
	}
	return mh.endJob(jobID, jobFolderJobEndsText)
}

func (mh *MessageHandler) endJob(jobID, reason string) error {
	if mh.turns.isReleased(jobID) {
		log.Info("🔁 Job %s is another agent's now; it is not ended here", jobID)
		return nil
	}
	if err := mh.sendJobCompleteMessage(jobID, reason); err != nil {
		return err
	}
	if err := mh.appState.RemoveQueuedMessagesForJob(jobID); err != nil {
		log.Warn("⚠️ Failed to clean up queued messages for ended job %s: %v", jobID, err)
	}
	if err := mh.appState.RemoveJob(jobID); err != nil {
		log.Error("❌ Failed to remove ended job %s, its next message ends it again: %v", jobID, err)
	}
	return nil
}

// noteMessageSeen keeps when a message of an agent with job folders first came, so a start that waits gives up
// within the hour the backend offers it again. A start that waits saves it in the state file.
func (mh *MessageHandler) noteMessageSeen(processedMessageID string) {
	if mh.jobFolders == nil || processedMessageID == "" {
		return
	}
	now := time.Now()
	mh.messagesSeen.Range(func(key, value any) bool {
		if now.Sub(value.(time.Time)) > jobStartHoldForgetTime {
			mh.messagesSeen.Delete(key)
		}
		return true
	})
	mh.messagesSeen.LoadOrStore(processedMessageID, now)
}

func (mh *MessageHandler) forgetHeldStart(processedMessageID string) {
	mh.messagesSeen.Delete(processedMessageID)
	if err := mh.appState.ForgetWaitingStart(processedMessageID); err != nil {
		log.Warn("⚠️ Failed to forget the wait of message %s: %v", processedMessageID, err)
	}
}

// holdJobStart leaves the message to be tried again, telling the thread once, also across a restart. After
// about an hour, or at once when trying again cannot help, the thread gets the second text and the message is
// answered.
func (mh *MessageHandler) holdJobStart(payload models.StartConversationPayload, waitsText, gaveUpText string, gaveUp bool) error {
	since := time.Now()
	if seen, ok := mh.messagesSeen.Load(payload.ProcessedMessageID); ok {
		since = seen.(time.Time)
	}
	if waiting, waits := mh.appState.GetWaitingStart(payload.ProcessedMessageID); waits {
		since = waiting.Since
	}
	if gaveUp || time.Since(since) >= jobStartHoldLimit {
		log.Warn("⏸️ Job %s did not start: %s", payload.JobID, gaveUpText)
		mh.forgetHeldStart(payload.ProcessedMessageID)
		mh.sendNotice(gaveUpText, payload.ProcessedMessageID, payload.JobID)
		return nil
	}
	log.Warn("⏸️ Job %s waits: %s", payload.JobID, waitsText)
	toldBefore, err := mh.appState.TellWaitingStart(payload.ProcessedMessageID, since, time.Now().Add(-jobStartHoldForgetTime))
	if err != nil {
		log.Warn("⚠️ Failed to save that job %s waits, a restart may tell its thread again: %v", payload.JobID, err)
	}
	if !toldBefore {
		mh.sendNotice(waitsText, payload.ProcessedMessageID, payload.JobID)
	}
	return errJobStartWaits
}

// toolContext keeps git, run by the coding tool of a job laid out in a job folder, from looking for a repository
// above the job folder: the job folder is none, and the home folder it is in can be one. git still finds each
// repo folder's own.
func toolContext(ctx context.Context, repos []models.JobRepo, folder string) context.Context {
	if len(repos) < 2 {
		return ctx
	}
	return clients.WithGitCeiling(ctx, filepath.Dir(folder))
}

// jobFolderRule is the line the rules of a job laid out in a job folder get.
func jobFolderRule(repos []models.JobRepo) string {
	if len(repos) < 2 {
		return ""
	}
	names := make([]string, 0, len(repos))
	for _, repo := range repos {
		names = append(names, repo.Repo)
	}
	last := len(names) - 1
	return fmt.Sprintf(jobFolderRuleLine, strings.Join(names[:last], ", ")+" and "+names[last])
}
