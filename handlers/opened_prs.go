package handlers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"nairid/clients"
	"nairid/core/log"
	"nairid/models"
	"nairid/services"
)

// openedClockSkew is how far this machine's clock may run ahead of GitHub's.
const openedClockSkew = 30 * time.Second

// watchForOpenedPullRequests stores each PR that the turn's tool calls seem to open, so that a restart before
// the thread is told does not lose it.
func (mh *MessageHandler) watchForOpenedPullRequests(ctx context.Context, jobID string) context.Context {
	turnBegan := time.Now()
	return services.WithToolCallWatch(ctx, func(call services.ToolCall) {
		opened := services.OpenedPullRequests(call)
		if len(opened) == 0 {
			return
		}
		if _, err := mh.appState.ChangeJob(jobID, func(stored *models.JobData) {
			for _, pullRequest := range opened {
				stored.PullRequestsToTell = append(stored.PullRequestsToTell, models.PullRequestToTell{
					URL: pullRequest.URL, Certain: pullRequest.Certain, TurnBegan: turnBegan,
				})
			}
		}); err != nil {
			log.Error("❌ Failed to store the PRs that job %s opened: %v", jobID, err)
		}
	})
}

// tellOpenedPullRequests posts one message with every PR the job's turn opened: the ones its tool calls opened,
// in any repository and on any branch, and the new ones on the job's own branches. A PR is told once.
func (mh *MessageHandler) tellOpenedPullRequests(ctx context.Context, jobID, processedMessageID string) {
	job, exists := mh.appState.GetJobData(jobID)
	if !exists || len(job.PullRequestsToTell) == 0 || mh.turns.isReleased(jobID) {
		return
	}
	confirmed := mh.confirmOpened(ctx, *job)
	if errors.Is(ctx.Err(), context.Canceled) {
		return // nairid stops: the next start tells them
	}
	var urls []string
	told := map[string]bool{}
	for _, url := range confirmed {
		if key := strings.ToLower(url); !told[key] && !job.WasAnnounced(url) {
			told[key] = true
			urls = append(urls, url)
		}
	}
	if len(urls) == 0 {
		if err := mh.appState.TellPullRequests(jobID, nil, nil); err != nil {
			log.Error("❌ Failed to store that job %s opened no PR: %v", jobID, err)
		}
		return
	}
	mh.turns.noteToldAboutWork(jobID)
	msg := newSystemMessage(pullRequestsOpenedText(urls), processedMessageID, jobID, nil)
	persist := func(entry *models.OutboxMessage) error { return mh.appState.TellPullRequests(jobID, urls, entry) }
	queue := func() error { return mh.messageSender.QueueMessageWith("cc_message", msg, nil, persist) }
	if mh.beforeSender.Load() {
		queue = func() error { return mh.messageSender.QueueMessageLaterWith("cc_message", msg, persist) }
	}
	if err := queue(); err != nil {
		log.Error("❌ Failed to tell job %s about the PRs it opened: %v", jobID, err)
	}
}

func (mh *MessageHandler) wasAnnounced(jobID, url string) bool {
	stored, exists := mh.appState.GetJobData(jobID)
	return exists && stored.WasAnnounced(url)
}

// confirmOpened gives the PRs to tell that GitHub says were made since their turn began. One that the tool call
// leaves in doubt must also be by the login the agent uses, and is dropped when GitHub cannot be read.
func (mh *MessageHandler) confirmOpened(ctx context.Context, job models.JobData) []string {
	ctx, cancel := context.WithTimeout(ctx, clients.PullRequestLookupTimeout)
	defer cancel()
	confirmed := make([]string, len(job.PullRequestsToTell))
	onItsBranch := func(url string) bool {
		return slices.ContainsFunc(job.PullRequestsToTell, func(toTell models.PullRequestToTell) bool {
			return toTell.Confirmed && strings.EqualFold(toTell.URL, url)
		})
	}
	var lookups sync.WaitGroup
	for i, toTell := range job.PullRequestsToTell {
		if onItsBranch(toTell.URL) {
			confirmed[i] = toTell.URL
			continue
		}
		if job.KnowsPullRequest(toTell.URL) {
			continue
		}
		lookups.Go(func() {
			pullRequest, err := mh.gitUseCase.PullRequestAt(ctx, job.WorktreePath, toTell.URL)
			if err != nil {
				log.Warn("⚠️ Failed to check on GitHub that job %s opened a PR (certain: %t): %v", job.JobID, toTell.Certain, err)
				if toTell.Certain {
					confirmed[i] = toTell.URL
				}
				return
			}
			madeInTurn := !pullRequest.CreatedAt.Before(toTell.TurnBegan.Add(-openedClockSkew))
			if madeInTurn && (toTell.Certain || pullRequest.ByThisLogin) {
				confirmed[i] = pullRequest.URL
			}
		})
	}
	lookups.Wait()
	return slices.DeleteFunc(confirmed, func(url string) bool { return url == "" })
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
