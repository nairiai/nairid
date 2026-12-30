package handlers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"nairid/clients"
	"nairid/core"
	"nairid/core/log"
	"nairid/models"
	"nairid/usecases"
)

// The texts of a job laid out in a job folder name the repo. The lines without a PR link of one save go in one
// message; a line with a PR link goes in a message of its own, since a message with a PR link becomes a PR card.
// The PRs a turn opened share one message, which becomes one card.
const (
	repoWorkSavedText          = "Work saved on %s. No PR is open."
	repoWorkSavedUncheckedText = "Work saved on %s." // GitHub did not answer which PR the branch has
	repoCouldNotSaveText       = "Nairi could not save the work in %s to GitHub: %s. It is still in the agent's folder. Mention the agent in this thread and ask it to push the work."
	repoCommitAddedText        = "New commit added: %s in %s%s"
	outsideFilesText           = "Files outside the repositories were not saved to GitHub: %s. They are still in the agent's folder."
	outsideFilesUnnamedText    = "Files outside the repositories were not saved to GitHub. They are still in the agent's folder."
	jobEndedUnsavedText        = "Nairi could not save all the work of this job to GitHub before it ended. It is still in the agent's folder, on %s."
	jobEndedFolderGoneText     = "Nairi could not save all the work of this job to GitHub before it ended. What is left of it is still on the agent, on %s."
	outsideFilesNamedAtMost    = 3
)

// threadPoster posts a text into a job's thread.
type threadPoster func(text, processedMessageID, jobID string)

// postLater is a threadPoster for recovery, which runs before the sender.
func (mh *MessageHandler) postLater(text, processedMessageID, jobID string) {
	mh.messageSender.QueueMessageLater("cc_message", models.BaseMessage{
		ID:   core.NewID("msg"),
		Type: models.MessageTypeSystemMessage,
		Payload: models.SystemMessagePayload{
			Message:            text,
			ProcessedMessageID: processedMessageID,
			JobID:              jobID,
		},
	})
}

// repoSaved is what the safety net did in one repo of a job laid out in a job folder.
type repoSaved struct {
	repo        models.JobRepo // as it is stored afterwards
	saved       usecases.SavedWork
	saveErr     error
	pullRequest *clients.OpenPullRequest
	isNew       bool
	openPRURL   string
	notSavedAt  string // the commit and the files of the work that could not be saved
	noPRKnown   bool   // GitHub answered that the branch has no open PR
	// The agent pushed the repo's branch itself, nairid had nothing to push, and the branch never had a PR.
	agentPushedWithoutPR bool
}

// couldNotSaveTold names a failed save as the repo stores it once told: the reason and the work's state.
func (result repoSaved) couldNotSaveTold() string {
	return saveFailureReason(result.saveErr) + " " + result.notSavedAt
}

var (
	errBranchNotOnGitHub = errors.New("the branch is not on GitHub")
	errRepoFolderChanged = errors.New("its folder is not as Nairi made it")
)

// saveJobFolderWork is saveWork for a job laid out in a job folder: piece by piece the same safety net and PR
// lookup, run for each of its repos. One repo that fails stops no other. A repo with nothing to save gets no
// line, and a repo whose branch is not on GitHub is not looked up. It reports whether work that is not on
// GitHub is still in a repo folder.
func (mh *MessageHandler) saveJobFolderWork(ctx context.Context, job models.JobData, processedMessageID, commitMessage string, tellFailure bool) (workLeft bool) {
	if job.Mode == models.AgentModeAsk {
		for _, repo := range job.Repos {
			mh.lookOnlyTurnEndedIn(job, repo)
		}
		mh.tellOpenedPullRequests(ctx, job.JobID, processedMessageID)
		return false
	}
	workLeft, _ = mh.saveRepos(ctx, job, processedMessageID, commitMessage, tellFailure, nil, mh.sendNotice)
	return workLeft
}

// lookOnlyTurnEndedIn runs after each turn of a look-only job laid out in a job folder, once for each repo:
// nothing is committed or pushed, and files the turn left are set aside, as in a one-repo job. The look-only
// warning of a later change belongs here, per repo.
func (mh *MessageHandler) lookOnlyTurnEndedIn(job models.JobData, repo models.JobRepo) {
	if err := usecases.CheckJobRepoFolder(job.WorktreePath, repo); err != nil {
		log.Warn("⚠️ Not looking at the folder of %s of look-only job %s: %v", repo.Repo, job.JobID, err)
		return
	}
	inRepo := job
	inRepo.WorktreePath = repo.WorktreePath
	mh.setAsideLookOnlyWork(inRepo)
}

// saveRepos saves the repos of a job that may change code, all of them or the ones only names, stores what it
// did for each, and posts into the thread. It gives what it did for each repo it saved. Its pushes and PR
// lookups stop once ctx ends.
func (mh *MessageHandler) saveRepos(
	ctx context.Context, job models.JobData, processedMessageID, commitMessage string, tellFailure bool, only map[string]bool, post threadPoster,
) (workLeft bool, results []repoSaved) {
	released := func() bool { return mh.turns.isReleased(job.JobID) }
	if released() {
		log.Info("🔁 Job %s went to another agent; nothing is saved for it", job.JobID)
		return true, nil
	}
	// A PR is new only if the stored job does not know it, so its message comes once also after a restart.
	known := make(map[string][]models.JobPullRequest, len(job.Repos))
	told := make(map[string]string, len(job.Repos))
	savedTold := make(map[string]string, len(job.Repos))
	for _, repo := range job.Repos {
		known[repo.Repo] = repo.PullRequests
		told[repo.Repo] = repo.CouldNotSaveTold
		savedTold[repo.Repo] = repo.WorkSavedTold
	}
	if stored, exists := mh.appState.GetJobData(job.JobID); exists {
		for _, repo := range stored.Repos {
			known[repo.Repo] = append(slices.Clone(known[repo.Repo]), repo.PullRequests...)
			told[repo.Repo] = repo.CouldNotSaveTold
			savedTold[repo.Repo] = repo.WorkSavedTold
		}
	}
	for _, repo := range job.Repos {
		if only != nil && !only[repo.Repo] {
			continue
		}
		repo.PullRequests = known[repo.Repo]
		repo.CouldNotSaveTold = told[repo.Repo]
		repo.WorkSavedTold = savedTold[repo.Repo]
		result, err := mh.saveRepoWork(ctx, job, repo, commitMessage, released)
		if errors.Is(err, usecases.ErrJobReleased) {
			log.Info("🔁 Job %s went to another agent before its work in %s was pushed; nothing more is pushed for it", job.JobID, repo.Repo)
			return true, nil
		}
		results = append(results, result)
	}
	var outside []string
	if !job.OutsideFilesTold {
		names, err := mh.gitUseCase.FilesOutsideRepos(job.WorktreePath, job.Repos)
		if err != nil {
			log.Warn("⚠️ Failed to look for files outside the repos of job %s: %v", job.JobID, err)
		}
		outside = names
	}

	var savedLines, failedLines, commitTexts []string
	nairidPushedWithoutPR := false
	for i, result := range results {
		switch {
		case result.saveErr != nil:
			if tellFailure && result.couldNotSaveTold() != result.repo.CouldNotSaveTold {
				failedLines = append(failedLines, fmt.Sprintf(repoCouldNotSaveText, repoInText(result.repo.Repo), saveFailureReason(result.saveErr)))
				results[i].repo.CouldNotSaveTold = result.couldNotSaveTold()
			}
		case result.agentPushedWithoutPR:
			savedLines = append(savedLines, fmt.Sprintf(repoWorkSavedText, branchInRepo(result.saved.Branch, result.repo.Repo)))
			results[i].repo.WorkSavedTold = result.saved.Branch
		case !result.saved.Pushed || result.isNew:
		case result.openPRURL != "":
			if text := mh.repoCommitAdded(result); text != "" {
				commitTexts = append(commitTexts, text)
			}
		case !result.noPRKnown:
			savedLines = append(savedLines, fmt.Sprintf(repoWorkSavedUncheckedText, branchInRepo(result.saved.Branch, result.repo.Repo)))
			results[i].repo.WorkSavedTold = result.saved.Branch
			nairidPushedWithoutPR = true
		default:
			savedLines = append(savedLines, fmt.Sprintf(repoWorkSavedText, branchInRepo(result.saved.Branch, result.repo.Repo)))
			results[i].repo.WorkSavedTold = result.saved.Branch
			nairidPushedWithoutPR = true
		}
	}
	tellSecureMode := nairidPushedWithoutPR && mh.secureMode && !job.SecureModeTold

	if _, err := mh.appState.ChangeJob(job.JobID, func(stored *models.JobData) {
		stored.Repos = withRepoResults(stored.Repos, results)
		stored.UnsavedWork = slices.ContainsFunc(stored.Repos, func(repo models.JobRepo) bool { return !repo.WorkOnGitHub })
		stored.SecureModeTold = stored.SecureModeTold || tellSecureMode
		stored.OutsideFilesTold = stored.OutsideFilesTold || len(outside) > 0
		for _, result := range results {
			if result.isNew {
				stored.PullRequestsToTell = append(stored.PullRequestsToTell, models.PullRequestToTell{URL: result.pullRequest.URL, Confirmed: true})
			}
		}
	}); err != nil {
		log.Error("❌ Failed to store the saved work of job %s: %v", job.JobID, err)
	}
	for _, result := range results {
		if !result.repo.WorkOnGitHub {
			workLeft = true
		}
	}

	mh.tellOpenedPullRequests(ctx, job.JobID, processedMessageID)
	for _, text := range commitTexts {
		post(text, processedMessageID, job.JobID)
	}
	lines := append(savedLines, failedLines...)
	if len(outside) > 0 {
		lines = append(lines, outsideFilesLine(outside))
	}
	if tellSecureMode {
		lines = append(lines, fmt.Sprintf(secureModeText, secureModeDocsURL))
	}
	if len(lines) > 0 {
		post(strings.Join(lines, "\n"), processedMessageID, job.JobID)
	}
	return workLeft, results
}

// saveRepoWork is the safety net and the PR lookup of saveWork in one repo folder of a job.
func (mh *MessageHandler) saveRepoWork(ctx context.Context, job models.JobData, repo models.JobRepo, commitMessage string, released func() bool) (repoSaved, error) {
	result := repoSaved{repo: repo}
	result.repo.WorkOnGitHub = false
	if err := usecases.CheckJobRepoFolder(job.WorktreePath, repo); err != nil {
		log.Error("❌ Not saving the work of job %s in %s: %v", job.JobID, repo.Repo, err)
		result.saveErr = errRepoFolderChanged
		return result, nil
	}
	jobBranch := cmp.Or(repo.BranchName, job.BranchName)
	saved, saveErr := mh.gitUseCase.SaveJobWorkWithin(ctx, repo.WorktreePath, jobBranch, commitMessage, released)
	if errors.Is(saveErr, usecases.ErrJobReleased) {
		return result, saveErr
	}
	if saveErr != nil {
		log.Error("❌ Failed to save the work of job %s in %s: %v", job.JobID, repo.Repo, saveErr)
		result.notSavedAt = mh.gitUseCase.WorkStateOf(repo.WorktreePath)
	} else {
		result.repo.CouldNotSaveTold = ""
	}
	result.saved, result.saveErr = saved, saveErr

	lookupErr := errBranchNotOnGitHub
	if saved.Branch != "" && (saved.Pushed || mh.gitUseCase.BranchIsOnGitHub(repo.WorktreePath, saved.Branch)) {
		result.pullRequest, lookupErr = mh.gitUseCase.OpenPullRequestOfBranchWithin(ctx, repo.WorktreePath, saved.Branch)
		if lookupErr != nil {
			log.Warn("⚠️ Failed to look up the open PR of job %s in %s: %v", job.JobID, repo.Repo, lookupErr)
		}
	}
	result.noPRKnown = lookupErr == nil && result.pullRequest == nil
	branch := saved.Branch
	if saveErr == nil && !saved.Pushed && result.pullRequest == nil {
		branch = jobBranch
	}
	result.repo.BranchName = cmp.Or(branch, jobBranch)
	if pullRequest := result.pullRequest; pullRequest != nil {
		result.isNew = !slices.ContainsFunc(repo.PullRequests, func(known models.JobPullRequest) bool {
			return known.Number == pullRequest.Number
		}) && !pullRequest.CreatedAt.Before(job.StartedAt.Truncate(time.Second)) && !mh.wasAnnounced(job.JobID, pullRequest.URL)
		result.openPRURL = pullRequest.URL
		result.repo.PullRequests = models.WithPullRequest(repo.PullRequests, pullRequest.ID(), pullRequest.URL)
	} else if lookupErr != nil && !errors.Is(lookupErr, errBranchNotOnGitHub) && len(repo.PullRequests) > 0 {
		result.openPRURL = repo.PullRequests[len(repo.PullRequests)-1].URL
	}
	result.repo.WorkOnGitHub = saveErr == nil
	result.repo.FilesPutAway = saveErr != nil && !saved.FilesLeft
	if saveErr == nil && !saved.Pushed && result.noPRKnown && len(repo.PullRequests) == 0 &&
		saved.Branch == jobBranch && repo.WorkSavedTold != saved.Branch {
		inRepo := job
		inRepo.WorktreePath, inRepo.BranchName = repo.WorktreePath, jobBranch
		result.agentPushedWithoutPR = mh.agentPushedTheJobBranchWithoutAnyPR(ctx, inRepo)
	}
	return result, nil
}

// withRepoResults puts what the save did for each repo into the stored repos, which may have changed since.
func withRepoResults(stored []models.JobRepo, results []repoSaved) []models.JobRepo {
	updated := slices.Clone(stored)
	for i := range updated {
		for _, result := range results {
			if result.repo.Repo != updated[i].Repo {
				continue
			}
			updated[i].BranchName = result.repo.BranchName
			updated[i].WorkOnGitHub = result.repo.WorkOnGitHub
			updated[i].FilesPutAway = result.repo.FilesPutAway
			updated[i].CouldNotSaveTold = result.repo.CouldNotSaveTold
			updated[i].WorkSavedTold = result.repo.WorkSavedTold
			if result.pullRequest != nil {
				updated[i].PullRequests = models.WithPullRequest(updated[i].PullRequests, result.pullRequest.ID(), result.pullRequest.URL)
			}
		}
	}
	return updated
}

// repoCommitAdded is "New commit added" with the repo named, its one PR link last. As in a one-repo job,
// there is no text without the commit and the repository's address.
func (mh *MessageHandler) repoCommitAdded(result repoSaved) string {
	repositoryURL, err := mh.gitUseCase.RepositoryURL(result.repo.WorktreePath)
	if err != nil {
		log.Warn("⚠️ Failed to read the address of %s for its commit link: %v", result.repo.Repo, err)
	}
	hash := result.saved.CommitHash
	if hash == "" || repositoryURL == "" {
		return ""
	}
	commit := fmt.Sprintf("[%s](%s/commit/%s)", hash[:min(7, len(hash))], stripAccessTokenFromURL(repositoryURL), hash)
	pullRequest := ""
	if number := extractPRNumber(result.openPRURL); number != "" {
		pullRequest = fmt.Sprintf(" [%s](%s)", number, result.openPRURL)
	}
	return fmt.Sprintf(repoCommitAddedText, commit, repoInText(result.repo.Repo), pullRequest)
}

// repoInText names a repo in a thread: owner/repo for a plain git name, "another repository" otherwise.
func repoInText(repo string) string {
	if plainGitName(repo) {
		return repo
	}
	return "another repository"
}

// branchInRepo names a branch of a repo in a thread, as "branch nairid/fix-login in acme/api".
func branchInRepo(branch, repo string) string {
	return branchPhrase(branch) + " in " + repoInText(repo)
}

// saveFailureReason says why in words nairid chose, as couldNotSaveNotice does.
func saveFailureReason(err error) string {
	reason := "git failed"
	for _, known := range []error{usecases.ErrWorkNotStaged, usecases.ErrCommitRefused, usecases.ErrPushRefused, errRepoFolderChanged} {
		if errors.Is(err, known) {
			reason = known.Error()
		}
	}
	return reason
}

// outsideFilesLine names at most a few of the files, only those whose names hold plain characters.
func outsideFilesLine(names []string) string {
	var shown []string
	for _, name := range names {
		if len(shown) < outsideFilesNamedAtMost && name != "" && textSafeBranch(name) == name {
			shown = append(shown, name)
		}
	}
	if len(shown) == 0 {
		return outsideFilesUnnamedText
	}
	list := strings.Join(shown, ", ")
	if more := len(names) - len(shown); more > 0 {
		list += fmt.Sprintf(" and %d more", more)
	}
	return fmt.Sprintf(outsideFilesText, list)
}

// keepWorkInJobFolderRepos runs before a turn of a job laid out in a job folder, in each repo folder, as
// keepWorkInJobFolder does in the folder of a one-repo job: work there that is not on GitHub is saved when the
// repo's last save did not leave all its work on GitHub, and files that are not the job's, such as a file put
// there by hand, are set aside under nairid's own refs and never pushed. errFolderNotSafe means files could not
// be set aside.
func (mh *MessageHandler) keepWorkInJobFolderRepos(job models.JobData) error {
	retry := make(map[string]bool)
	for _, repo := range job.Repos {
		if err := usecases.CheckJobRepoFolder(job.WorktreePath, repo); err != nil {
			log.Warn("⚠️ Not looking at the folder of %s of job %s: %v", repo.Repo, job.JobID, err)
			continue
		}
		work, err := mh.gitUseCase.FolderWork(repo.WorktreePath)
		if err != nil {
			log.Warn("⚠️ Failed to read the work of job %s in %s; it stays as it is: %v", job.JobID, repo.Repo, err)
			continue
		}
		if !work.Unsaved() {
			continue
		}
		jobsWork := job.UnsavedWork && !repo.WorkOnGitHub && job.Mode != models.AgentModeAsk && !mh.turns.isReleased(job.JobID)
		if work.Dirty && (!jobsWork || repo.FilesPutAway) {
			if _, err := mh.gitUseCase.SetWorkAside(repo.WorktreePath, usecases.NoJob); err != nil {
				log.Error("❌ Failed to set aside the files in %s of job %s: %v", repo.Repo, job.JobID, err)
				return errFolderNotSafe
			}
			log.Info("📦 Set aside files in %s of job %s that are no job's work to save", repo.Repo, job.JobID)
		}
		if jobsWork {
			retry[repo.Repo] = true
		}
	}
	if len(retry) > 0 {
		mh.saveRepos(context.Background(), job, job.ProcessedMessageID, usecases.SavedWorkCommitMessage, false, retry, mh.sendNotice)
	}
	return nil
}

// saveJobFolderBeforeItEnds runs the safety net once more before a job laid out in a job folder ends, so the
// clean-up can remove its folder. Work it still cannot save keeps the folder, and the thread is told once on
// which branches it is. Where the agent removed a repo folder itself, only that repo's commits are left, on its
// branch in the agent's clone, so the text then does not say the work is in the agent's folder. Once ctx has
// ended nothing is sent: the work stays where it is, and is told the same way.
func (mh *MessageHandler) saveJobFolderBeforeItEnds(ctx context.Context, job models.JobData, post threadPoster) {
	if job.Mode == models.AgentModeAsk || !job.UnsavedWork {
		return
	}
	unsaved := make(map[string]bool)
	for _, repo := range job.Repos {
		if !repo.WorkOnGitHub {
			unsaved[repo.Repo] = true
		}
	}
	_, results := mh.saveRepos(ctx, job, job.ProcessedMessageID, usecases.SavedWorkCommitMessage, false, unsaved, post)
	var where []string
	text := jobEndedUnsavedText
	for _, result := range results {
		if !result.repo.WorkOnGitHub {
			where = append(where, branchInRepo(result.repo.BranchName, result.repo.Repo))
			if _, err := os.Lstat(result.repo.WorktreePath); errors.Is(err, fs.ErrNotExist) {
				text = jobEndedFolderGoneText
			}
		}
	}
	if len(where) > 0 {
		log.Warn("⚠️ Job %s ends with work that is not on GitHub; its folder stays", job.JobID)
		post(fmt.Sprintf(text, joinWithAnd(where)), job.ProcessedMessageID, job.JobID)
	}
}

func joinWithAnd(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

// reposForTurn marks every repo of a job laid out in a job folder as possibly holding work that is not on
// GitHub while its turn runs, as the job itself is marked: a turn that never ends leaves its work to the job.
func reposForTurn(repos []models.JobRepo) []models.JobRepo {
	if len(repos) == 0 {
		return repos
	}
	marked := slices.Clone(repos)
	for i := range marked {
		marked[i].WorkOnGitHub = false
		marked[i].FilesPutAway = false
	}
	return marked
}
