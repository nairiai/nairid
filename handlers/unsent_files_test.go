package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"nairid/clients"
	"nairid/models"
	"nairid/utils"
)

// fileBackend takes uploads and replies, each with the status it is set to.
type fileBackend struct {
	mu                         sync.Mutex
	uploadStatus, submitStatus int
	uploads                    int // tries
	stored                     []string
	replies                    []models.AssistantMessagePayload
}

func (b *fileBackend) set(upload, submit int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.uploadStatus, b.submitStatus = upload, submit
}

func (b *fileBackend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch r.URL.Path {
	case "/api/agents/attachments":
		b.uploads++
		if b.uploadStatus == http.StatusCreated {
			_, header, _ := r.FormFile("file")
			b.stored = append(b.stored, header.Filename)
		}
		w.WriteHeader(b.uploadStatus)
		_, _ = fmt.Fprintf(w, `{"attachment_id":"att_%d"}`, len(b.stored))
	case "/api/agents/messages":
		var msg struct {
			Payload models.AssistantMessagePayload
		}
		_ = json.NewDecoder(r.Body).Decode(&msg)
		if b.submitStatus == http.StatusOK && msg.Payload.Message != "" {
			b.replies = append(b.replies, msg.Payload)
		}
		w.WriteHeader(b.submitStatus)
		_, _ = w.Write([]byte(`{}`))
	}
}

func (b *fileBackend) seen() (uploads int, stored []string, replies []models.AssistantMessagePayload) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.uploads, append([]string(nil), b.stored...), append([]models.AssistantMessagePayload(nil), b.replies...)
}

type fileTurn struct {
	statePath, filesDir, url string
}

// sender is what a fresh nairid process has after it loaded its state.
func (f fileTurn) sender(t *testing.T) (*MessageSender, *models.AppState) {
	t.Helper()
	appState, _, err := RestoreAppState(f.statePath)
	if err != nil {
		t.Fatal(err)
	}
	client := clients.NewAgentsApiClient("test-key", f.url, "agent")
	ms := newMessageSenderForTest(NewConnectionState(), client, &mockWS{})
	ms.SetOutbox(appState)
	ms.SetUnsentFiles(utils.NewUnsentFiles(f.filesDir, client))
	return ms, appState
}

// finishTurnWithFile ends a turn that left report.txt, against a backend that answers uploads with status.
func finishTurnWithFile(t *testing.T, backend *fileBackend, status int) fileTurn {
	t.Helper()
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	server := httptest.NewServer(backend)
	t.Cleanup(server.Close)
	turn := fileTurn{filepath.Join(t.TempDir(), "state.json"), filepath.Join(t.TempDir(), "unsent-files"), server.URL}
	backend.set(status, http.StatusServiceUnavailable)

	agent := &effortRecordingAgent{model: "gpt-5.5"}
	agent.duringTurn = func() {
		if err := os.WriteFile(filepath.Join(configDir, "attachments", "j1", "report.txt"), []byte("content"), 0600); err != nil {
			t.Errorf("write the file: %v", err)
		}
	}
	handler := startHandlerLikeAFreshProcess(t, agent, turn.statePath, server.URL)
	handler.messageSender.SetOutbox(handler.appState)
	handler.messageSender.SetUnsentFiles(utils.NewUnsentFiles(turn.filesDir, handler.agentsApiClient))
	err := handler.handleStartConversation(context.Background(), models.BaseMessage{
		ID: "msg_0", Type: models.MessageTypeStartConversation,
		Payload: models.StartConversationPayload{JobID: "j1", Message: "hello", ProcessedMessageID: "cmsg_0"},
	})
	if err != nil {
		t.Fatalf("turn: %v", err)
	}
	return turn
}

func requireNoFilesLeft(t *testing.T, turn fileTurn) {
	t.Helper()
	if left, _ := filepath.Glob(filepath.Join(turn.filesDir, "*")); len(left) != 0 {
		t.Errorf("files still on disk after the delivery: %v", left)
	}
}

func TestAFileSurvivesAnOutageAndARestart(t *testing.T) {
	backend := &fileBackend{}
	turn := finishTurnWithFile(t, backend, http.StatusServiceUnavailable)

	// More tries than a broken upload gets, but without a connection they don't count.
	ms, _ := turn.sender(t)
	for range 2 * maxUploadFailures {
		clear(ms.retryAt)
		ms.resendOutbox()
	}
	if _, stored, replies := backend.seen(); len(stored)+len(replies) != 0 {
		t.Fatalf("during the outage: stored %v, replies %v", stored, replies)
	}

	// The upload works again before the replies do: a restart must not upload the file twice.
	backend.set(http.StatusCreated, http.StatusServiceUnavailable)
	ms, _ = turn.sender(t)
	ms.resendOutbox()
	backend.set(http.StatusCreated, http.StatusOK)
	ms, appState := turn.sender(t)
	ms.resendOutbox()
	ms.resendOutbox()

	_, stored, replies := backend.seen()
	if len(stored) != 1 || stored[0] != "report.txt" {
		t.Errorf("stored %v, want report.txt once", stored)
	}
	if len(replies) != 1 || len(replies[0].AttachmentIDs) != 1 || replies[0].AttachmentIDs[0] != "att_1" {
		t.Fatalf("replies %+v, want one with att_1", replies)
	}
	if strings.Contains(replies[0].Message, "could not attach") {
		t.Errorf("the reply has a note about a file it has: %q", replies[0].Message)
	}
	if left := appState.OutboxCount(); left != 0 {
		t.Errorf("%d replies left in the outbox", left)
	}
	requireNoFilesLeft(t, turn)
}

func TestAReplySaysSoWhenItsUploadKeepsFailing(t *testing.T) {
	backend := &fileBackend{}
	turn := finishTurnWithFile(t, backend, http.StatusServiceUnavailable)
	backend.set(http.StatusServiceUnavailable, http.StatusOK)
	ms, _ := turn.sender(t)
	ms.connectionState.SetConnected(true)

	for try := range maxUploadFailures {
		if _, _, replies := backend.seen(); len(replies) != 0 {
			t.Fatalf("the reply went out after %d tries", try)
		}
		clear(ms.retryAt)
		ms.resendOutbox()
	}

	_, _, replies := backend.seen()
	if len(replies) != 1 || !strings.Contains(replies[0].Message, `could not attach "report.txt"`) {
		t.Fatalf("replies %+v, want one that names the missing file", replies)
	}
	requireNoFilesLeft(t, turn)
}

func TestARefusedUploadIsNotTriedAgain(t *testing.T) {
	backend := &fileBackend{}
	turn := finishTurnWithFile(t, backend, http.StatusRequestEntityTooLarge)
	backend.set(http.StatusCreated, http.StatusOK)
	ms, _ := turn.sender(t)
	ms.resendOutbox()

	uploads, _, replies := backend.seen()
	if uploads != 1 {
		t.Errorf("%d uploads, want 1", uploads)
	}
	if len(replies) != 1 || !strings.Contains(replies[0].Message, "status 413") {
		t.Fatalf("replies %+v, want one that says the upload was refused", replies)
	}
}

// A reply of the same job waits behind the one with the file, and the sender's queue stays free meanwhile.
func TestAReplyWithAFileKeepsItsPlaceInTheJob(t *testing.T) {
	backend := &fileBackend{}
	turn := finishTurnWithFile(t, backend, http.StatusServiceUnavailable)
	ms, _ := turn.sender(t)
	go ms.processQueue()
	t.Cleanup(ms.Close)
	ms.QueueMessage("cc_message", replyFor("msg_later", "j1"))
	backend.set(http.StatusCreated, http.StatusOK)
	ms.pendingMu.Lock()
	clear(ms.retryAt)
	ms.pendingMu.Unlock()
	ms.kickRetrier()

	waitUntil(t, func() bool { _, _, replies := backend.seen(); return len(replies) == 2 })
	_, _, replies := backend.seen()
	if len(replies[0].AttachmentIDs) != 1 || replies[1].Message != "hi" {
		t.Errorf("replies out of order: %+v", replies)
	}
}

func TestReconnectedResendsBeforeTheBackoffEnds(t *testing.T) {
	waits := map[time.Duration]bool{}
	for range 20 {
		synctest.Test(t, func(t *testing.T) {
			api := &jobFailingHTTP{failJob: "job_1"}
			ms, appState := newOutboxSender(t, api)
			if err := appState.AddOutboxMessage(models.OutboxMessage{
				ID: "msg_1", Event: "cc_message", Data: mustJSON(replyFor("msg_1", "job_1")), QueuedAt: time.Now(),
			}); err != nil {
				t.Fatal(err)
			}
			go ms.processQueue()
			defer ms.Close()
			synctest.Wait()
			api.mu.Lock()
			api.failJob = ""
			api.mu.Unlock()

			start := time.Now()
			ms.connectionState.SetConnected(true)
			ms.Reconnected()
			for appState.OutboxCount() > 0 && time.Since(start) < time.Minute {
				time.Sleep(10 * time.Millisecond)
			}
			took := time.Since(start)
			if took > reconnectSpread+time.Second {
				t.Errorf("resent %s after the reconnect, want at most %s", took, reconnectSpread)
			}
			waits[took.Round(time.Second)] = true
			if got := len(api.sentIDs()); got != 2 {
				t.Errorf("sent %d times, want the failed one and one more", got)
			}
		})
	}
	if len(waits) < 3 {
		t.Errorf("20 agents resent at only %d different seconds", len(waits))
	}
}
