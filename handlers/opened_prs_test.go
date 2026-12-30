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

// onGitHub makes gh answer for the PR behind url.
func (r *safetyNetRepo) onGitHub(url string, createdAt time.Time) {
	r.t.Helper()
	answer := fmt.Sprintf(`{"number":1,"url":%q,"createdAt":%q}`, url, createdAt.UTC().Format(time.RFC3339))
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
	cases := []struct {
		name    string
		call    services.ToolCall
		created time.Time // zero when GitHub cannot be read
		told    bool
	}{
		{"made in the turn", ghPRCreate(apiPR), time.Now(), true},
		{"older than the turn", ghPRCreate(apiPR), time.Now().Add(-time.Hour), false},
		{"GitHub cannot be read", ghPRCreate(apiPR), time.Time{}, true},
		{"there already", existing, time.Now().Add(-time.Hour), false},
		{"there already, GitHub cannot be read", existing, time.Time{}, false},
		{"only read", services.ToolCall{Name: "Bash", Input: "gh pr view 41", Output: apiPR}, time.Now(), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newSafetyNetRepo(t, "1", &turnScriptAgent{calls: [][]services.ToolCall{{c.call}}})
			if !c.created.IsZero() {
				r.onGitHub(apiPR, c.created)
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
