package handlers

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nairid/models"
	"nairid/services"
)

const (
	apiPR  = "https://github.com/acme/api/pull/41"
	webPR  = "https://github.com/acme/web/pull/7"
	docsPR = "https://github.com/acme/docs/pull/3"
)

// onGitHub makes gh answer for the PR behind url, opened by the agent's login.
func (r *safetyNetRepo) onGitHub(url string, createdAt time.Time) {
	r.t.Helper()
	r.onGitHubBy(url, createdAt, true)
}

func (r *safetyNetRepo) onGitHubBy(url string, createdAt time.Time, thisLogin bool) {
	r.t.Helper()
	answer := fmt.Sprintf(`{"data":{"resource":{"url":%q,"createdAt":%q,"viewerDidAuthor":%t}}}`,
		url, createdAt.UTC().Format(time.RFC3339), thisLogin)
	if err := os.WriteFile(filepath.Join(r.ghDir, "view-"+strings.ReplaceAll(url, "/", "_")), []byte(answer), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// startTurn and replyTurn run a turn as the agent does, so its tool calls are seen.
func (r *safetyNetRepo) startTurn(jobID, processedMessageID string, mode models.AgentMode) []string {
	r.handler.runTurn(jobID, processedMessageID, func(ctx context.Context) error {
		msg := startOf(jobID, processedMessageID)
		payload := msg.Payload.(models.StartConversationPayload)
		payload.Mode = mode
		msg.Payload = payload
		return r.handler.handleStartConversation(ctx, msg)
	})
	return r.noticesOf(processedMessageID)
}

func (r *safetyNetRepo) replyTurn(jobID, processedMessageID string) []string {
	r.handler.runTurn(jobID, processedMessageID, func(ctx context.Context) error {
		return r.handler.handleUserMessage(ctx, followUpTo(jobID, processedMessageID))
	})
	return r.noticesOf(processedMessageID)
}

func ghPRCreate(url string) services.ToolCall {
	return services.ToolCall{Name: "Bash", Input: "gh pr create --fill", Output: url + "\n"}
}

func expectNotices(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s told %q, want %q", what, got, want)
	}
}

func TestEveryPullRequestATurnOpenedIsInOneMessageAndToldOnce(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{calls: [][]services.ToolCall{
				{ghPRCreate(apiPR), ghPRCreate(webPR), ghPRCreate(webPR)},
				{ghPRCreate(apiPR), ghPRCreate(docsPR)},
				{ghPRCreate(webPR)},
			}}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			for _, url := range []string{apiPR, webPR, docsPR} {
				r.onGitHub(url, time.Now())
			}
			// The job's branch has the first PR too, which the branch lookup finds.
			agent.turns = []func(string){func(dir string) {
				commitIn(t, r.git, "fix.txt")(dir)
				r.git(dir, "push", "-q", "-u", "origin", "HEAD")
				r.openPRs(`[{"number":41,"url":"` + apiPR + `","createdAt":"` + time.Now().UTC().Format(time.RFC3339) + `","isCrossRepository":false}]`)
			}}

			expectNotices(t, "the first turn", r.startTurn("j1", "cmsg_1", models.AgentModeExecute),
				"Agent opened 2 pull requests:\n- [acme/api #41]("+apiPR+")\n- [acme/web #7]("+webPR+")")
			expectNotices(t, "a later turn", r.replyTurn("j1", "cmsg_2"), "Agent opened a [pull request]("+docsPR+")")
			expectNotices(t, "a turn with no new PR", r.replyTurn("j1", "cmsg_3"))
			if got := r.job("j1").AnnouncedPullRequests; !slices.Equal(got, []string{apiPR, webPR, docsPR}) {
				t.Errorf("stored %q as told", got)
			}
		})
	}
}

func TestAPullRequestOnAnotherBranchIsToldBeforeTheSavedWork(t *testing.T) {
	agent := &turnScriptAgent{calls: [][]services.ToolCall{{ghPRCreate(webPR)}}}
	r := newSafetyNetRepo(t, "1", agent)
	r.onGitHub(webPR, time.Now())
	agent.turns = []func(string){writeIn(t, "fix.txt")}

	notices := r.startTurn("j1", "cmsg_1", models.AgentModeExecute)
	expectNotices(t, "the turn", notices, "Agent opened a [pull request]("+webPR+")",
		"Work saved on branch "+r.job("j1").BranchName+". No PR is open.")
}

func TestOnlyPullRequestsMadeInTheTurnAreTold(t *testing.T) {
	existing := services.ToolCall{Name: "Bash", Input: "gh pr create --fill", Output: "already exists:\n" + apiPR, Failed: true}
	unsure := services.ToolCall{Name: "Bash", Input: "gh pr create --fill | tail -1", Output: apiPR}
	cases := []struct {
		name    string
		call    services.ToolCall
		created time.Time // zero when GitHub cannot be read
		told    bool
		byOther bool
	}{
		{"made in the turn", ghPRCreate(apiPR), time.Now(), true, false},
		{"older than the turn", ghPRCreate(apiPR), time.Now().Add(-time.Hour), false, false},
		{"GitHub cannot be read", ghPRCreate(apiPR), time.Time{}, true, false},
		{"there already", existing, time.Now().Add(-time.Hour), false, false},
		{"there already, GitHub cannot be read", existing, time.Time{}, false, false},
		{"there already, made just now", existing, time.Now(), false, false},
		{"unsure, by the agent", unsure, time.Now(), true, false},
		{"unsure, by someone else", unsure, time.Now(), false, true},
		{"unsure, GitHub cannot be read", unsure, time.Time{}, false, false},
		{"only read", services.ToolCall{Name: "Bash", Input: "gh pr view 41", Output: apiPR}, time.Now(), false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newSafetyNetRepo(t, "1", &turnScriptAgent{calls: [][]services.ToolCall{{c.call}}})
			if !c.created.IsZero() {
				r.onGitHubBy(apiPR, c.created, !c.byOther)
			}
			var want []string
			if c.told {
				want = []string{"Agent opened a [pull request](" + apiPR + ")"}
			}
			expectNotices(t, "the turn", r.startTurn("j1", "cmsg_1", models.AgentModeExecute), want...)
		})
	}
}

func TestPullRequestsAreToldWithoutARepositoryInAskModeAndAfterAFailedTurn(t *testing.T) {
	want := "Agent opened a [pull request](" + webPR + ")"
	t.Run("no repository", func(t *testing.T) {
		r := newSafetyNetRepo(t, "1", &turnScriptAgent{calls: [][]services.ToolCall{{ghPRCreate(webPR)}}})
		r.onGitHub(webPR, time.Now())
		r.handler.appState.SetRepositoryContext(&models.RepositoryContext{})
		expectNotices(t, "the turn", r.startTurn("j1", "cmsg_1", models.AgentModeExecute), want)
	})
	t.Run("ask mode", func(t *testing.T) {
		r := newSafetyNetRepo(t, "2", &turnScriptAgent{calls: [][]services.ToolCall{{ghPRCreate(webPR)}}})
		r.onGitHub(webPR, time.Now())
		expectNotices(t, "the turn", r.startTurn("j1", "cmsg_1", models.AgentModeAsk), want)
	})
	t.Run("failed turn", func(t *testing.T) {
		r := newSafetyNetRepo(t, "1", &turnScriptAgent{
			calls: [][]services.ToolCall{{ghPRCreate(webPR)}}, failFirstTurn: errors.New("the tool broke"),
		})
		r.onGitHub(webPR, time.Now())
		if got := r.startTurn("j1", "cmsg_1", models.AgentModeExecute); !slices.Contains(got, want) {
			t.Errorf("the turn told %q, want %q in it", got, want)
		}
	})
}

func TestPullRequestsNotToldBeforeARestartAreToldAfterIt(t *testing.T) {
	r := newSafetyNetRepo(t, "1", &turnScriptAgent{})
	r.onGitHub(webPR, time.Now())
	r.startTurn("j1", "cmsg_1", models.AgentModeExecute)
	r.handler.messageSender.SetOutbox(r.handler.appState)
	if _, err := r.handler.appState.ChangeJob("j1", func(stored *models.JobData) {
		stored.PullRequestsToTell = []models.PullRequestToTell{
			{URL: apiPR, Confirmed: true}, {URL: webPR, TurnBegan: time.Now().Add(-time.Second)},
		}
		stored.PullRequests = []models.JobPullRequest{{Number: 41, URL: apiPR}}
	}); err != nil {
		t.Fatal(err)
	}
	stopping, stop := context.WithCancel(context.Background())
	stop()
	r.handler.tellOpenedPullRequests(stopping, "j1", "cmsg_1")
	if left := r.job("j1").PullRequestsToTell; len(left) != 2 {
		t.Errorf("a stop during the lookups left %+v to tell", left)
	}
	for range 2 {
		RecoverJobs(r.handler.appState, r.handler.gitUseCase, nil, r.handler)
	}

	var texts []string
	for _, entry := range r.handler.appState.GetAllOutboxMessages() {
		texts = append(texts, string(entry.Data))
	}
	if len(texts) != 1 || !strings.Contains(texts[0], "Agent opened 2 pull requests:") {
		t.Errorf("the outbox holds %q, want one message with both PRs", texts)
	}
	job := r.job("j1")
	if !slices.Equal(job.AnnouncedPullRequests, []string{apiPR, webPR}) || len(job.PullRequestsToTell) != 0 {
		t.Errorf("stored %q as told and %+v as not told", job.AnnouncedPullRequests, job.PullRequestsToTell)
	}
}
