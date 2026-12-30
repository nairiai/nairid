package handlers

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"nairid/clients"
	"nairid/core/log"
	"nairid/models"
	"nairid/services"
)

// openedClockSkew is how far this machine's clock may run ahead of GitHub's.
const openedClockSkew = 2 * time.Minute

// tellOpenedPullRequests posts one message with every PR the turn opened: the ones its tool calls opened, in
// any repository and on any branch, and newOnBranches, found on the job's own branches. A PR is told once.
func (mh *MessageHandler) tellOpenedPullRequests(
	ctx context.Context, job models.JobData, newOnBranches []string, processedMessageID string, post threadPoster,
) {
	if mh.turns.isReleased(job.JobID) {
		return
	}
	opened, turnBegan := mh.turns.takeOpenedPullRequests(job.JobID)
	found := append(mh.confirmOpened(ctx, job, opened, turnBegan), newOnBranches...)

	var links []string
	told := map[string]bool{}
	for _, url := range found {
		key := strings.ToLower(url)
		if told[key] || mh.wasAnnounced(job.JobID, url) {
			continue
		}
		told[key] = true
		links = append(links, url)
	}
	if len(links) == 0 {
		return
	}
	// Stored first, so a restart in between does not tell them twice.
	if _, err := mh.appState.ChangeJob(job.JobID, func(stored *models.JobData) {
		stored.AnnouncedPullRequests = append(stored.AnnouncedPullRequests, links...)
	}); err != nil {
		log.Error("❌ Failed to store the PRs job %s is told about: %v", job.JobID, err)
	}
	post(pullRequestsOpenedText(links), processedMessageID, job.JobID)
}

func (mh *MessageHandler) wasAnnounced(jobID, url string) bool {
	stored, exists := mh.appState.GetJobData(jobID)
	return exists && stored.WasAnnounced(url)
}

// confirmOpened keeps the PRs that GitHub says were made since the turn began. When GitHub cannot be read, it
// keeps the ones whose tool call leaves no doubt.
func (mh *MessageHandler) confirmOpened(
	ctx context.Context, job models.JobData, opened []services.OpenedPullRequest, turnBegan time.Time,
) []string {
	ctx, cancel := context.WithTimeout(ctx, clients.PullRequestLookupTimeout)
	defer cancel()
	confirmed := make([]string, len(opened))
	var lookups sync.WaitGroup
	for i, candidate := range opened {
		if job.KnowsPullRequest(candidate.URL) {
			continue
		}
		lookups.Go(func() {
			pullRequest, err := mh.gitUseCase.PullRequestAt(ctx, job.WorktreePath, candidate.URL)
			if err != nil {
				log.Warn("⚠️ Failed to check on GitHub that job %s opened a PR (certain: %t): %v", job.JobID, candidate.Certain, err)
				if candidate.Certain {
					confirmed[i] = candidate.URL
				}
				return
			}
			if !pullRequest.CreatedAt.Before(turnBegan.Add(-openedClockSkew)) {
				confirmed[i] = pullRequest.URL
			}
		})
	}
	lookups.Wait()
	var urls []string
	for _, url := range confirmed {
		if url != "" {
			urls = append(urls, url)
		}
	}
	return urls
}

// The backend turns these texts into a card. One that knows only the single PR shows the list as it is.
func pullRequestsOpenedText(urls []string) string {
	if len(urls) == 1 {
		return pullRequestOpenedText(urls[0])
	}
	lines := []string{fmt.Sprintf("Agent opened %d pull requests:", len(urls))}
	for _, url := range urls {
		lines = append(lines, fmt.Sprintf("- [%s](%s)", pullRequestName(url), url))
	}
	return strings.Join(lines, "\n")
}

// pullRequestName is "acme/api #7" for https://github.com/acme/api/pull/7.
func pullRequestName(url string) string {
	repo, number, _ := strings.Cut(strings.TrimPrefix(url, "https://github.com/"), "/pull/")
	return repo + " #" + number
}
