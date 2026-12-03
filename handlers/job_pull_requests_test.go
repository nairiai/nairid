package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gammazero/workerpool"

	"nairid/core"
	"nairid/models"
)

const openedPRURL = "https://github.com/acme/api/pull/42"

func quietBackend(t *testing.T) string {
	t.Helper()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(backend.Close)
	return backend.URL
}

func startOf(jobID, processedMessageID string) models.BaseMessage {
	return models.BaseMessage{
		ID:   "msg_" + processedMessageID,
		Type: models.MessageTypeStartConversation,
		Payload: models.StartConversationPayload{
			JobID: jobID, Message: "fix the login test", ProcessedMessageID: processedMessageID, Mode: models.AgentModeExecute,
		},
	}
}

func followUpTo(jobID, processedMessageID string) models.BaseMessage {
	return models.BaseMessage{
		ID:      "msg_" + processedMessageID,
		Type:    models.MessageTypeUserMessage,
		Payload: models.UserMessagePayload{JobID: jobID, Message: "and the signup test", ProcessedMessageID: processedMessageID},
	}
}

// The job of a thread that was open while the agent moved from nairid 0.0.142 to this version.
const stateSavedBy0142 = `{
  "agent_id": "agent",
  "jobs": {
    "j1": {
      "job_id": "j1",
      "branch_name": "",
      "claude_session_id": "session-1",
      "pull_request_id": "41",
      "last_message": "",
      "processed_message_id": "cmsg_0",
      "message_link": "",
      "status": "completed",
      "mode": "execute",
      "updated_at": "2026-12-01T10:00:00Z"
    }
  },
  "queued_messages": {}
}`

func TestAJobFromTheOlderVersionGoesOnWithItsPRInTheList(t *testing.T) {
	t.Setenv("NAIRI_CONFIG_DIR", t.TempDir())
	backendURL := quietBackend(t)
	statePath := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(statePath, []byte(stateSavedBy0142), 0o600); err != nil {
		t.Fatal(err)
	}
	agent := &effortRecordingAgent{}

	bootStarted := time.Now()
	handler := startHandlerLikeAFreshProcess(t, agent, statePath, backendURL)
	bootEnded := time.Now()
	firstLoad, _ := handler.appState.GetJobData("j1")
	if firstLoad.StartedAt.Before(bootStarted) || firstLoad.StartedAt.After(bootEnded) {
		t.Errorf("StartedAt = %v, want the first load, between %v and %v", firstLoad.StartedAt, bootStarted, bootEnded)
	}

	if err := handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_1")); err != nil {
		t.Fatalf("follow-up: %v", err)
	}
	handler = startHandlerLikeAFreshProcess(t, agent, statePath, backendURL)

	job, _ := handler.appState.GetJobData("j1")
	if want := []models.JobPullRequest{{Number: 41}}; !reflect.DeepEqual(job.PullRequests, want) {
		t.Errorf("PullRequests = %+v, want %+v", job.PullRequests, want)
	}
	if job.PullRequestID != "41" {
		t.Errorf("PullRequestID = %q, want it kept as \"41\"", job.PullRequestID)
	}
	if !job.StartedAt.Equal(firstLoad.StartedAt) {
		t.Errorf("StartedAt = %v after a turn and a restart, want the first load %v", job.StartedAt, firstLoad.StartedAt)
	}
	if want := []string{"continue:"}; !reflect.DeepEqual(agent.turns, want) {
		t.Errorf("turns = %v, want the old session continued: %v", agent.turns, want)
	}
}

func TestEveryWriteOfAFollowUpKeepsThePRListAndTheStart(t *testing.T) {
	t.Setenv("NAIRI_CONFIG_DIR", t.TempDir())
	agent := &effortRecordingAgent{}
	handler := startHandlerLikeAFreshProcess(t, agent, filepath.Join(t.TempDir(), "state.json"), quietBackend(t))
	began := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	pullRequests := []models.JobPullRequest{{Number: 41, URL: "https://github.com/acme/api/pull/41"}}
	if err := handler.appState.UpdateJobData("j1", models.JobData{
		JobID: "j1", ClaudeSessionID: "session-1", PullRequestID: "41", Status: models.JobStatusCompleted,
		Mode: models.AgentModeExecute, StartedAt: began, PullRequests: pullRequests,
	}); err != nil {
		t.Fatal(err)
	}
	assertKept := func(when string) {
		t.Helper()
		job, _ := handler.appState.GetJobData("j1")
		if !job.StartedAt.Equal(began) || !reflect.DeepEqual(job.PullRequests, pullRequests) {
			t.Errorf("%s the job has StartedAt %v and PRs %+v, want %v and %+v", when, job.StartedAt, job.PullRequests, began, pullRequests)
		}
	}
	agent.duringTurn = func() { assertKept("while a follow-up runs,") }

	if err := handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_1")); err != nil {
		t.Fatalf("follow-up: %v", err)
	}
	assertKept("after a follow-up,")

	agent.nextTurnErr = errors.New("the CLI crashed")
	if err := handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_2")); err == nil {
		t.Fatal("the follow-up was meant to fail")
	}
	assertKept("after a follow-up that failed,")

	stopped, stop := context.WithCancel(context.Background())
	stop()
	err := handler.handleUserMessage(stopped, followUpTo("j1", "cmsg_3"))
	if _, ok := core.IsTurnStopped(err); !ok {
		t.Fatalf("follow-up returned %v, want the turn stopped", err)
	}
	assertKept("after a follow-up that was stopped,")
}

func TestEveryWriteOfAStartKeepsTheStart(t *testing.T) {
	t.Setenv("NAIRI_CONFIG_DIR", t.TempDir())
	agent := &effortRecordingAgent{}
	handler := startHandlerLikeAFreshProcess(t, agent, filepath.Join(t.TempDir(), "state.json"), quietBackend(t))
	ctx := context.Background()
	startedAt := func(jobID string) time.Time {
		job, _ := handler.appState.GetJobData(jobID)
		return job.StartedAt
	}
	assertBetween := func(what string, got, from, to time.Time) {
		t.Helper()
		if got.Before(from) || got.After(to) {
			t.Errorf("%s: StartedAt = %v, want the start of the job, between %v and %v", what, got, from, to)
		}
	}

	var savedWhileRunning time.Time
	agent.duringTurn = func() { savedWhileRunning = startedAt("j1") }
	before := time.Now()
	if err := handler.handleStartConversation(ctx, startOf("j1", "cmsg_1")); err != nil {
		t.Fatalf("start: %v", err)
	}
	assertBetween("while the first turn runs", savedWhileRunning, before, time.Now())
	if got := startedAt("j1"); !got.Equal(savedWhileRunning) {
		t.Errorf("after the first turn StartedAt = %v, want %v", got, savedWhileRunning)
	}
	agent.duringTurn = nil

	agent.failsNextStart = true
	before = time.Now()
	if err := handler.handleStartConversation(ctx, startOf("j2", "cmsg_2")); err == nil {
		t.Fatal("the first turn was meant to fail")
	}
	failedTurnStart := startedAt("j2")
	assertBetween("after a first turn that failed", failedTurnStart, before, time.Now())
	if err := handler.handleUserMessage(ctx, followUpTo("j2", "cmsg_3")); err != nil {
		t.Fatalf("reply after the failed first turn: %v", err)
	}
	if got := startedAt("j2"); !got.Equal(failedTurnStart) {
		t.Errorf("the reply that started the job over moved StartedAt from %v to %v", failedTurnStart, got)
	}

	stopped, stop := context.WithCancel(ctx)
	stop()
	before = time.Now()
	err := handler.handleStartConversation(stopped, startOf("j3", "cmsg_4"))
	if _, ok := core.IsTurnStopped(err); !ok {
		t.Fatalf("start returned %v, want the turn stopped", err)
	}
	if job, _ := handler.appState.GetJobData("j3"); job.ClaudeSessionID == "" {
		t.Fatal("the stopped turn kept no session, so the write that keeps one was not tested")
	}
	assertBetween("after a first turn that was stopped", startedAt("j3"), before, time.Now())
}

// A start for a job that has a row: a restart replays its first turn, or a reply starts over a job
// that has no session, or a job whose worktree is gone starts fresh.
func TestAStartForAJobThatHasARowKeepsItsPRListAndItsStart(t *testing.T) {
	began := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	pullRequests := []models.JobPullRequest{{Number: 41, URL: "https://github.com/acme/api/pull/41"}}
	for _, tc := range []struct {
		turn      string
		failsTurn bool
		stopsTurn bool
	}{
		{turn: "finishes"},
		{turn: "fails", failsTurn: true},
		{turn: "is stopped", stopsTurn: true},
	} {
		t.Run("the turn "+tc.turn, func(t *testing.T) {
			t.Setenv("NAIRI_CONFIG_DIR", t.TempDir())
			agent := &effortRecordingAgent{failsNextStart: tc.failsTurn}
			handler := startHandlerLikeAFreshProcess(t, agent, filepath.Join(t.TempDir(), "state.json"), quietBackend(t))
			if err := handler.appState.UpdateJobData("j1", models.JobData{
				JobID: "j1", PullRequestID: "none", Status: models.JobStatusCompleted, StartedAt: began, PullRequests: pullRequests,
			}); err != nil {
				t.Fatal(err)
			}
			assertKept := func(when string) {
				t.Helper()
				job, _ := handler.appState.GetJobData("j1")
				if !job.StartedAt.Equal(began) || !reflect.DeepEqual(job.PullRequests, pullRequests) {
					t.Errorf("%s the job has StartedAt %v and PRs %+v, want %v and %+v", when, job.StartedAt, job.PullRequests, began, pullRequests)
				}
			}
			agent.duringTurn = func() { assertKept("while the turn runs,") }
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			if tc.stopsTurn {
				stop()
			}

			err := handler.handleStartConversation(ctx, startOf("j1", "cmsg_1"))

			_, stopped := core.IsTurnStopped(err)
			if tc.stopsTurn != stopped || tc.failsTurn != (err != nil && !stopped) {
				t.Fatalf("the start returned %v", err)
			}
			if len(agent.turns) != 1 {
				t.Fatalf("the CLI ran %d times, want once", len(agent.turns))
			}
			assertKept("after the turn,")
		})
	}
}

func TestAStartDroppedBeforeItRanKeepsThePRListAndTheStart(t *testing.T) {
	f := newStopFixture(t)
	began := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	pullRequests := []models.JobPullRequest{{Number: 41, URL: "https://github.com/acme/api/pull/41"}}
	if err := f.handler.appState.UpdateJobData("j1", models.JobData{
		JobID: "j1", ClaudeSessionID: "session-1", PullRequestID: "41", Status: models.JobStatusCompleted,
		StartedAt: began, PullRequests: pullRequests,
	}); err != nil {
		t.Fatal(err)
	}
	pool := workerpool.New(1)
	busy := make(chan struct{})
	pool.Submit(func() { <-busy })
	defer close(busy)
	dispatcher := NewJobDispatcher(f.handler, pool, f.handler.appState)
	f.handler.SetJobEvictor(dispatcher)
	dispatcher.Dispatch(startMessage("0"))

	f.handler.stopTurn("j1", "U1", "2026-12-01T10:00:00Z")

	if stop := waitForStop(t, f.outbox); stop.Outcome != models.TurnStopOutcomeStopped || stop.ProcessedMessageID != "cmsg_0" {
		t.Fatalf("turn_stopped = %+v, want stopped for cmsg_0", stop)
	}
	if job, _ := f.handler.appState.GetJobData("j1"); !job.StartedAt.Equal(began) || !reflect.DeepEqual(job.PullRequests, pullRequests) {
		t.Errorf("the dropped start left StartedAt %v and PRs %+v, want %v and %+v", job.StartedAt, job.PullRequests, began, pullRequests)
	}
}

func fakeGitHub(t *testing.T, createOutput string) (pullRequestsOpened func() int) {
	t.Helper()
	bin := t.TempDir()
	opened := filepath.Join(bin, "opened")
	created := filepath.Join(bin, "created")
	if err := os.WriteFile(created, []byte(createOutput+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncase \"$1 $2\" in\n" +
		"\"pr list\") if [ -f '" + opened + "' ]; then echo '[{\"number\":42}]'; else echo '[]'; fi ;;\n" +
		"\"pr create\") echo opened >> '" + opened + "'; cat '" + created + "' ;;\n" +
		"\"pr view\") case \"$*\" in *\"--json url\"*) echo " + openedPRURL + " ;; esac ;;\n" +
		"esac\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() int {
		content, _ := os.ReadFile(opened)
		return strings.Count(string(content), "opened")
	}
}
