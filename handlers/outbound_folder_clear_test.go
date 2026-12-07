//go:build !windows

package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"nairid/internal/testsupport"
	"nairid/models"
)

// A job folder that held only a skipped entry is cleared after the turn, so the entry is not found again.
func TestATurnClearsAJobFolderThatHeldOnlySkippedEntries(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	var uploads atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/agents/attachments" {
			uploads.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()
	outsideFile := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(outsideFile, []byte("kept"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(configDir, "attachments", "j1", "notes.txt")
	agent := &effortRecordingAgent{model: "gpt-5.5"}
	agent.duringTurn = func() {
		if err := os.Symlink(outsideFile, link); err != nil {
			t.Errorf("link into the job folder: %v", err)
		}
	}
	handler := startHandlerLikeAFreshProcess(t, agent, filepath.Join(t.TempDir(), "state.json"), backend.URL)
	requireCleared := func(turn string) {
		t.Helper()
		if _, err := os.Lstat(link); !os.IsNotExist(err) {
			t.Errorf("after the %s the link is still in the job folder: %v", turn, err)
		}
		if content, err := os.ReadFile(outsideFile); err != nil || string(content) != "kept" {
			t.Errorf("after the %s the link's target changed: %q, %v", turn, content, err)
		}
		if n := uploads.Load(); n != 0 {
			t.Errorf("after the %s %d upload(s) were made", turn, n)
		}
	}

	err := handler.handleStartConversation(context.Background(), models.BaseMessage{
		ID:      "msg_0",
		Type:    models.MessageTypeStartConversation,
		Payload: models.StartConversationPayload{JobID: "j1", Message: "hello", ProcessedMessageID: "cmsg_0"},
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	requireCleared("start")

	err = handler.handleUserMessage(context.Background(), models.BaseMessage{
		ID:      "msg_1",
		Type:    models.MessageTypeUserMessage,
		Payload: models.UserMessagePayload{JobID: "j1", Message: "and again", ProcessedMessageID: "cmsg_1"},
	})
	if err != nil {
		t.Fatalf("reply: %v", err)
	}
	requireCleared("reply")
}

// A file over the size limit is not sent and leaves the job folder after its turn like a sent one, so a later
// turn does not find it, try it or log it again.
func TestATurnClearsAFileOverTheSizeLimitSoItIsNotTriedAgain(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	logs := testsupport.CaptureLog(t)
	var uploads atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/agents/attachments" {
			uploads.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()
	big := filepath.Join(configDir, "attachments", "j1", "big.bin")
	agent := &effortRecordingAgent{model: "gpt-5.5"}
	turns := 0
	agent.duringTurn = func() {
		turns++
		if turns > 1 {
			return
		}
		if err := os.WriteFile(big, nil, 0600); err != nil {
			t.Errorf("put a file in the job folder: %v", err)
		}
		if err := os.Truncate(big, 50*1024*1024+1); err != nil {
			t.Errorf("make the file larger than the limit: %v", err)
		}
	}
	handler := startHandlerLikeAFreshProcess(t, agent, filepath.Join(t.TempDir(), "state.json"), backend.URL)
	requireSkippedOnce := func(turn string) {
		t.Helper()
		if _, err := os.Lstat(big); !os.IsNotExist(err) {
			t.Errorf("after the %s the file is still in the job folder: %v", turn, err)
		}
		if n := uploads.Load(); n != 0 {
			t.Errorf("after the %s %d upload(s) were made", turn, n)
		}
		if logged := logs.String(); strings.Count(logged, "Skipping outbound attachment big.bin: it has 52428801 bytes or more") != 1 {
			t.Errorf("after the %s the skip of big.bin is not logged once:\n%s", turn, logged)
		}
	}

	err := handler.handleStartConversation(context.Background(), models.BaseMessage{
		ID:      "msg_0",
		Type:    models.MessageTypeStartConversation,
		Payload: models.StartConversationPayload{JobID: "j1", Message: "hello", ProcessedMessageID: "cmsg_0"},
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	requireSkippedOnce("start")

	err = handler.handleUserMessage(context.Background(), models.BaseMessage{
		ID:      "msg_1",
		Type:    models.MessageTypeUserMessage,
		Payload: models.UserMessagePayload{JobID: "j1", Message: "and again", ProcessedMessageID: "cmsg_1"},
	})
	if err != nil {
		t.Fatalf("reply: %v", err)
	}
	requireSkippedOnce("reply")
}
