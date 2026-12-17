package handlers

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nairid/clients"
	"nairid/core/log"
	"nairid/models"
)

func shutDownForTest(t *testing.T) {
	t.Helper()
	MarkShuttingDown()
	t.Cleanup(func() { shuttingDown.Store(false) })
}

// runBlockedTurn runs a turn of cmsg_1 that holds until release is closed, and returns once it runs.
func runBlockedTurn(t *testing.T, handler *MessageHandler) (release chan struct{}) {
	t.Helper()
	release, running := make(chan struct{}), make(chan struct{})
	go handler.runTurn("j1", "cmsg_1", func(context.Context) error {
		close(running)
		<-release
		return nil
	})
	<-running
	return release
}

func TestShutdown_NoTurnStartsAndItsMessageStaysForRedelivery(t *testing.T) {
	t.Setenv("NAIRI_CONFIG_DIR", t.TempDir())
	backend := newPollBackend(t)
	live := bootAgentProcess(t, filepath.Join(t.TempDir(), "state.json"), backend.URL)
	t.Cleanup(live.sender.Close)
	live.handler.HandleMessage(firstMessage())
	live.waitForOutbox(t)
	shutDownForTest(t)

	if err := live.handler.PersistQueuedMessage(followUpMessage()); err != nil {
		t.Fatal(err)
	}
	live.handler.HandleMessage(followUpMessage())

	if _, continues := live.agent.runs(); len(continues) != 0 {
		t.Errorf("ran %d turns after the shutdown signal", len(continues))
	}
	if live.state.IsMessageDone("cmsg_2") || backend.ackedIDs()["cmsg_2"] {
		t.Error("a message whose turn never started was finished or acked")
	}
	if !queuedIDs(live.state)["cmsg_2"] {
		t.Error("a message whose turn never started left the recovery queue")
	}
	job, _ := live.state.GetJobData("j1")
	if job.Status != models.JobStatusCompleted || job.ProcessedMessageID != "cmsg_1" {
		t.Errorf("the job changed although no turn ran: %+v", job)
	}
}

func TestShutdown_WaitForTurnsEndsAsSoonAsTheRunningTurnEnds(t *testing.T) {
	f := newStopFixture(t)
	release := runBlockedTurn(t, f.handler)
	shutDownForTest(t)
	if got := f.handler.RunningTurns(); got != 1 {
		t.Fatalf("%d running turns, want 1", got)
	}
	time.AfterFunc(100*time.Millisecond, func() { close(release) })

	waiting, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	started := time.Now()
	if !f.handler.WaitForTurns(waiting) {
		t.Fatal("the wait gave up although the turn ended")
	}
	if waited := time.Since(started); waited > 5*time.Second {
		t.Errorf("the wait went on %s after the turn ended", waited)
	}
	if !f.handler.appState.IsMessageDone("cmsg_1") {
		t.Error("the wait ended before the turn finished its message")
	}
}

func TestShutdown_WaitForTurnsGivesUpAtItsDeadline(t *testing.T) {
	f := newStopFixture(t)
	release := runBlockedTurn(t, f.handler)
	// The turn logs as it ends, so it must end before the next test swaps the logger.
	t.Cleanup(func() {
		close(release)
		ended, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if !f.handler.WaitForTurns(ended) {
			t.Error("the released turn did not end")
		}
	})

	waiting, stop := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer stop()
	if f.handler.WaitForTurns(waiting) {
		t.Fatal("the wait reported every turn ended while one still runs")
	}
	if got := f.handler.RunningTurns(); got != 1 {
		t.Errorf("%d running turns, want 1", got)
	}
}

// Its CLI was stopped by the shutdown: the job stays in progress, the message unacked, and the restart
// runs it again in the same session.
func TestAFollowUpStoppedByShutdownRunsAgainAfterTheRestart(t *testing.T) {
	t.Setenv("NAIRI_CONFIG_DIR", t.TempDir())
	followUp := followUpMessage()
	backend := newPollBackend(t, offerOf(t, followUp.Payload.(models.UserMessagePayload)))
	live := bootAgentProcess(t, filepath.Join(t.TempDir(), "state.json"), backend.URL)
	live.handler.HandleMessage(firstMessage())
	live.waitForOutbox(t)
	t.Cleanup(func() { shuttingDown.Store(false) })
	live.agent.onRun = func(context.Context, string) error {
		MarkShuttingDown()
		return fmt.Errorf("Claude command failed: %w", clients.ErrStoppedForShutdown)
	}
	if err := live.handler.PersistQueuedMessage(followUp); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	log.SetWriterWithLevel(&logged, slog.LevelInfo)
	live.handler.HandleMessage(followUp)
	log.SetWriterWithLevel(os.Stdout, slog.Level(1000))
	live.sender.Close()
	shuttingDown.Store(false)

	// A planned stop: one line at Info, nothing that reads as a failure.
	stopLine := `level=INFO msg="🛑 Turn for job j1 stopped for shutdown; it runs again after restart"`
	if got := strings.Count(logged.String(), stopLine); got != 1 {
		t.Errorf("logged the stop %d times, want once:\n%s", got, logged.String())
	}
	if strings.Contains(logged.String(), "level=ERROR") || strings.Contains(logged.String(), "❌") {
		t.Errorf("the stop was logged as a failure:\n%s", logged.String())
	}

	job, _ := live.state.GetJobData("j1")
	stopped := job.Status == models.JobStatusInProgress && job.ClaudeSessionID == "session-1"
	if !stopped || job.ProcessedMessageID != "cmsg_2" {
		t.Fatalf("job after the shutdown is %+v, want it in progress on cmsg_2 in session-1", job)
	}
	if live.state.IsMessageDone("cmsg_2") || backend.ackedIDs()["cmsg_2"] {
		t.Error("the stopped turn's message was finished or acked")
	}
	for _, call := range live.http.getCalls() {
		if call.Type == models.MessageTypeSystemMessage {
			t.Errorf("the stopped turn told its thread: %+v", call.Payload)
		}
	}

	restarted := bootAgentProcess(t, live.statePath, backend.URL)
	restarted.recoverAndPoll(t, "cmsg_2")
	_, continues := restarted.agent.runs()
	resumed := len(continues) == 1 && continues[0].sessionID == "session-1"
	if !resumed || !strings.Contains(continues[0].prompt, followUpText) {
		t.Fatalf("after the restart ran %+v, want the follow up once in session-1", continues)
	}
	if got := repliesTo(t, restarted.http.getCalls(), "cmsg_2"); len(got) != 1 {
		t.Errorf("got %d replies to the follow up, want 1", len(got))
	}
	if !backend.ackedIDs()["cmsg_2"] {
		t.Error("the follow up was not acked once it ran")
	}
}

// A socket message waited for a connection that never comes back on shutdown, and every message queued
// behind it, and so every turn, waited with it.
func TestSender_ClosingTheConnectionFreesTheSendQueue(t *testing.T) {
	connection := NewConnectionState()
	httpMock := &mockHTTP{}
	ms := newMessageSenderForTest(connection, httpMock, &mockWS{})
	go ms.processQueue()
	t.Cleanup(ms.Close)

	queued := make(chan struct{})
	go func() {
		defer close(queued)
		for range 3 {
			ms.QueueMessage("cc_message", makeTestMessage(models.MessageTypeProcessingMessage).Data)
		}
		ms.QueueMessage("cc_message", makeTestMessage(models.MessageTypeAssistantMessage).Data)
	}()
	select {
	case <-queued:
		t.Fatal("socket messages went out without a connection")
	case <-time.After(200 * time.Millisecond):
	}

	connection.Close()
	select {
	case <-queued:
	case <-time.After(5 * time.Second):
		t.Fatal("the send queue stayed blocked after the connection was closed")
	}
	waitUntil(t, func() bool { return len(httpMock.getCalls()) == 1 })
}

func TestFlushOutbox_TriesARepliesStillBackingOff(t *testing.T) {
	api := &jobFailingHTTP{failJob: "job_a"}
	ms, appState := newOutboxSender(t, api)
	if err := appState.AddOutboxMessage(models.OutboxMessage{
		ID: "msg_a", Event: "cc_message", Data: mustJSON(replyFor("msg_a", "job_a")), QueuedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	ms.resendOutbox()
	api.mu.Lock()
	api.failJob = ""
	api.mu.Unlock()

	if left := ms.FlushOutbox(5 * time.Second); left != 0 {
		t.Errorf("%d replies left after the flush, want 0", left)
	}
	if sent := api.sentIDs(); len(sent) != 2 {
		t.Errorf("sent %v, want the reply again despite its backoff", sent)
	}
}

// blockingHTTP never answers until released, as a backend that hangs.
type blockingHTTP struct{ release chan struct{} }

func (h *blockingHTTP) SubmitMessage(models.BaseMessage) error {
	<-h.release
	return nil
}

func TestFlushOutbox_StopsAtItsTimeout(t *testing.T) {
	api := &blockingHTTP{release: make(chan struct{})}
	t.Cleanup(func() { close(api.release) })
	ms, appState := newOutboxSender(t, api)
	if err := appState.AddOutboxMessage(models.OutboxMessage{
		ID: "msg_a", Event: "cc_message", Data: mustJSON(replyFor("msg_a", "job_a")), QueuedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	if left := ms.FlushOutbox(100 * time.Millisecond); left != 1 {
		t.Errorf("%d replies left, want the undelivered one kept", left)
	}
	if waited := time.Since(started); waited > 3*time.Second {
		t.Errorf("the flush took %s against a 100ms timeout", waited)
	}
}
