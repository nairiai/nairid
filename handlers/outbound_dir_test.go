package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"nairid/models"
)

// Each turn gets the job's own folder for files sent to the user, and the folder is there when the turn starts.
func TestEveryTurnGetsTheJobsOwnOutboundDir(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()
	jobDir := filepath.Join(configDir, "attachments", "j1")
	agent := &effortRecordingAgent{model: "gpt-5.5"}
	agent.duringTurn = func() {
		if info, err := os.Stat(jobDir); err != nil || !info.IsDir() {
			t.Errorf("the job's folder is missing when the turn starts: %v", err)
		}
	}
	handler := startHandlerLikeAFreshProcess(t, agent, filepath.Join(t.TempDir(), "state.json"), backend.URL)

	err := handler.handleStartConversation(context.Background(), models.BaseMessage{
		ID:      "msg_0",
		Type:    models.MessageTypeStartConversation,
		Payload: models.StartConversationPayload{JobID: "j1", Message: "hello", ProcessedMessageID: "cmsg_0"},
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(configDir, "attachments")); err != nil {
		t.Fatal(err)
	}
	err = handler.handleUserMessage(context.Background(), models.BaseMessage{
		ID:      "msg_1",
		Type:    models.MessageTypeUserMessage,
		Payload: models.UserMessagePayload{JobID: "j1", Message: "and again", ProcessedMessageID: "cmsg_1"},
	})
	if err != nil {
		t.Fatalf("reply: %v", err)
	}

	if want := []string{jobDir, jobDir}; !slices.Equal(agent.outboundDirs, want) {
		t.Errorf("turns got folders %q, want %q", agent.outboundDirs, want)
	}
}

func TestJobOwnOutboundDirOpensOnlyTheJobsOwnFolder(t *testing.T) {
	attachments := filepath.Join(t.TempDir(), "attachments")
	for _, jobID := range []string{"", ".", "..", "../j2", "j1/../j2", "j1/sub"} {
		if got := jobOwnOutboundDir(filepath.Join(attachments, jobID), jobID); got != "" {
			t.Errorf("job ID %q opens %q", jobID, got)
		}
	}
	own := filepath.Join(attachments, "j1")
	if got := jobOwnOutboundDir(own, "j1"); got != own {
		t.Errorf("job j1 opens %q, want %q", got, own)
	}
	if got := jobOwnOutboundDir("", "j1"); got != "" {
		t.Errorf("a folder that could not be made opens %q", got)
	}
}
