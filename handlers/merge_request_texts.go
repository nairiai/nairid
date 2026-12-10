package handlers

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"nairid/clients"
	"nairid/models"
	"nairid/usecases"
)

// threadWords are the texts of a one-repo job that name where its work is saved and what the agent opens there:
// GitHub and pull requests, or GitLab and merge requests. Each GitLab text means what its GitHub twin means.
type threadWords struct {
	workSaved          string
	workSavedUnchecked string
	secureMode         string
	couldNotSave       string
	pullNotUndone      string
	pullConflict       string
	lookOnlyOpened     string
	requestEnded       string
	branchDeleted      string
}

var gitHubWords = threadWords{
	workSaved:          workSavedText,
	workSavedUnchecked: workSavedUncheckedText,
	secureMode:         secureModeText,
	couldNotSave:       couldNotSaveText,
	pullNotUndone:      pullNotUndoneText,
	pullConflict:       pullConflictNote,
	lookOnlyOpened:     " opened a pull request",
	requestEnded:       pullRequestEndedNote,
	branchDeleted:      branchDeletedNote,
}

var gitLabWords = threadWords{
	workSaved:          "Work saved on %s. No merge request is open.",
	workSavedUnchecked: workSavedUncheckedText,
	secureMode:         "This agent runs in secure mode, so it cannot push or open MRs by itself. How to allow it: %s",
	couldNotSave:       "Nairi could not save this work to GitLab: %s. It is still in the agent's folder. Mention the agent in this thread and ask it to push the work.",
	pullNotUndone:      "Nairi cannot start this turn: the agent's folder could not be brought up to date with GitLab, and that could not be undone. %s",
	pullConflict:       "The old branch got new commits on GitLab that conflict with your work, so your work, with all its commits and files, moved to a fresh branch. You are on a fresh branch. The old branch was %s. Its MR, if it has one, does not get these commits.",
	lookOnlyOpened:     " opened a merge request",
	requestEnded:       mergeRequestEndedNote,
	branchDeleted:      gitLabBranchDeletedNote,
}

// GitLab's words for the lines of a job laid out in a job folder, for when a job folder holds repos on GitLab.
const (
	gitLabRepoWorkSavedText       = "Work saved on %s. No merge request is open."
	gitLabRepoCouldNotSaveText    = "Nairi could not save the work in %s to GitLab: %s. It is still in the agent's folder. Mention the agent in this thread and ask it to push the work."
	gitLabOutsideFilesText        = "Files outside the repositories were not saved to GitLab: %s. They are still in the agent's folder."
	gitLabOutsideFilesUnnamedText = "Files outside the repositories were not saved to GitLab. They are still in the agent's folder."
	gitLabJobEndedUnsavedText     = "Nairi could not save all the work of this job to GitLab before it ended. It is still in the agent's folder, on %s."
	gitLabJobEndedFolderGoneText  = "Nairi could not save all the work of this job to GitLab before it ended. What is left of it is still on the agent, on %s."
)

func isGitLab(address clients.RepoAddress) bool { return address.Kind == clients.RepoKindGitLab }

// wordsOf are GitLab's words for a repo at an address on GitLab, GitHub's for any other.
func wordsOf(address clients.RepoAddress) threadWords {
	if isGitLab(address) {
		return gitLabWords
	}
	return gitHubWords
}

// words are the words of the agent's home repo, the one repo of a job that is not laid out in a job folder.
func (mh *MessageHandler) words() threadWords { return wordsOf(mh.gitUseCase.HomeRepo()) }

// workSavedNotice says "No PR is open." only when noRequestKnown: GitHub, or GitLab, answered that the branch has
// no open PR, or nairid just made the branch.
func (w threadWords) workSavedNotice(branch string, noRequestKnown, tellSecureMode bool) string {
	format := w.workSavedUnchecked
	if noRequestKnown {
		format = w.workSaved
	}
	text := fmt.Sprintf(format, branchPhrase(branch))
	if tellSecureMode {
		text += " " + fmt.Sprintf(w.secureMode, secureModeDocsURL)
	}
	return text
}

// couldNotSaveNotice says why in words nairid chose. Git's own output goes to the log only.
func (w threadWords) couldNotSaveNotice(err error) string {
	reason := "git failed"
	for _, known := range []error{usecases.ErrWorkNotStaged, usecases.ErrCommitRefused, usecases.ErrPushRefused} {
		if errors.Is(err, known) {
			reason = known.Error()
		}
	}
	return fmt.Sprintf(w.couldNotSave, reason)
}

func (w threadWords) pullNotUndoneNotice() string {
	return fmt.Sprintf(w.pullNotUndone, folderHelpText())
}

// knownRequests are the PRs the job knows, or its merge requests when its repo is at an address on GitLab.
func knownRequests(job models.JobData, address clients.RepoAddress) []models.JobPullRequest {
	if isGitLab(address) {
		return job.MergeRequests
	}
	return job.PullRequests
}

// openRequestURL is openPullRequestURL, or the link of the job's open merge request when its repo is at an address
// on GitLab.
func openRequestURL(job *models.JobData, address clients.RepoAddress) string {
	if !isGitLab(address) {
		return openPullRequestURL(job)
	}
	if job == nil {
		return ""
	}
	number, err := strconv.Atoi(job.MergeRequestID)
	if err != nil {
		return ""
	}
	for _, mergeRequest := range job.MergeRequests {
		if mergeRequest.Number == number {
			return mergeRequest.URL
		}
	}
	return ""
}

// rememberOpenRequest keeps request as the job's open PR, or as its open merge request when its repo is at an
// address on GitLab, under keys of their own.
func rememberOpenRequest(job *models.JobData, address clients.RepoAddress, request *clients.OpenPullRequest) {
	if isGitLab(address) {
		job.MergeRequestID = request.ID()
		job.MergeRequests = models.WithMergeRequest(job.MergeRequests, request.ID(), request.URL)
		return
	}
	job.PullRequestID = request.ID()
	job.PullRequests = models.WithPullRequest(job.PullRequests, request.ID(), request.URL)
}

func mergeRequestOpenedText(link string) string {
	return fmt.Sprintf("Agent opened a [merge request](%s)", link)
}

// gitLabCommitLink is the page of commit in the project at address, the address read at start.
func gitLabCommitLink(address clients.RepoAddress, commit string) string {
	return "https://" + address.String() + "/-/commit/" + commit
}

// sendGitLabActivity is sendGitActivitySystemMessage for a repo at an address on GitLab: the card says merge
// request, a commit links to its page in the project, and the merge request is written !12.
func (mh *MessageHandler) sendGitLabActivity(result *usecases.AutoCommitResult, address clients.RepoAddress, slackMessageID, jobID string) error {
	var message string
	switch {
	case result.JustCreatedPR && result.PullRequestLink != "":
		message = mergeRequestOpenedText(result.PullRequestLink)
	case !result.JustCreatedPR && result.CommitHash != "":
		message = fmt.Sprintf("New commit added: [%s](%s)", result.CommitHash[:min(7, len(result.CommitHash))], gitLabCommitLink(address, result.CommitHash))
		if at := strings.LastIndex(result.PullRequestLink, "/"); at >= 0 && at < len(result.PullRequestLink)-1 {
			message += fmt.Sprintf(" in [!%s](%s)", result.PullRequestLink[at+1:], result.PullRequestLink)
		}
	default:
		return nil
	}
	if err := mh.sendSystemMessage(message, slackMessageID, jobID); err != nil {
		return fmt.Errorf("failed to send the merge request message: %w", err)
	}
	return nil
}
