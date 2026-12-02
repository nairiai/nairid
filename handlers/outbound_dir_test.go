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

	realConfigDir, err := filepath.EvalSymlinks(configDir)
	if err != nil {
		t.Fatal(err)
	}
	realJobDir := filepath.Join(realConfigDir, "attachments", "j1")
	if want := []string{realJobDir, realJobDir}; !slices.Equal(agent.outboundDirs, want) {
		t.Errorf("turns got folders %q, want %q", agent.outboundDirs, want)
	}
}

func TestJobOwnOutboundDirOpensOnlyTheJobsOwnFolder(t *testing.T) {
	attachments := filepath.Join(realTempDir(t), "attachments")
	if err := os.Mkdir(attachments, 0775); err != nil {
		t.Fatal(err)
	}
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

func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// A relative config folder setting still gives the tool an absolute path to the job's folder.
func TestJobOwnOutboundDirIsAbsoluteForARelativeConfigFolder(t *testing.T) {
	cwd := realTempDir(t)
	t.Chdir(cwd)
	if err := os.MkdirAll(filepath.Join("rel-cfg", "attachments", "j1"), 0775); err != nil {
		t.Fatal(err)
	}

	got := jobOwnOutboundDir(filepath.Join("rel-cfg", "attachments", "j1"), "j1")
	if want := filepath.Join(cwd, "rel-cfg", "attachments", "j1"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A config folder kept elsewhere behind a link gives the tool the real job folder.
func TestJobOwnOutboundDirResolvesALinkedConfigFolder(t *testing.T) {
	realConfig := realTempDir(t)
	if err := os.MkdirAll(filepath.Join(realConfig, "attachments", "j1"), 0775); err != nil {
		t.Fatal(err)
	}
	linkedConfig := filepath.Join(realTempDir(t), "config")
	if err := os.Symlink(realConfig, linkedConfig); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}

	got := jobOwnOutboundDir(filepath.Join(linkedConfig, "attachments", "j1"), "j1")
	if want := filepath.Join(realConfig, "attachments", "j1"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
