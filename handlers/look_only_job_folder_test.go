package handlers

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nairid/models"
)

// A look-only job laid out in a job folder gets no look-only check. The job folder is not a repo, so git
// run there would read the repo above it, here the home folder.
func TestALookOnlyJobInAJobFolderRunsNoGitInTheJobFolder(t *testing.T) {
	f := newJobFolderFixture(t)
	f.git(f.home, "init", "-q", "-b", "main")
	f.git(f.home, "commit", "-q", "--allow-empty", "-m", "the person's home")
	calls := filepath.Join(t.TempDir(), "calls")
	gitWrapper(t, "echo \"$(pwd -P) $*\" >> '"+calls+"'")

	msg := startOf("j1", "cmsg_1")
	payload := msg.Payload.(models.StartConversationPayload)
	payload.Mode = models.AgentModeAsk
	msg.Payload = payload
	if err := f.handler.handleStartConversation(context.Background(), msg); err != nil {
		t.Fatalf("start: %v", err)
	}
	f.reply(t, "j1", "cmsg_2")

	folder, err := filepath.EvalSymlinks(f.folderOf("j1"))
	if err != nil {
		t.Fatal(err)
	}
	if job := f.job(t, "j1"); !usesJobFolder(job) {
		t.Fatalf("the job is not laid out in a job folder: %+v", job)
	}
	ran, _ := os.ReadFile(calls)
	for _, line := range strings.Split(strings.TrimSpace(string(ran)), "\n") {
		if strings.HasPrefix(line, folder+" ") {
			t.Errorf("git ran in the job folder itself: %s", strings.TrimPrefix(line, folder+" "))
		}
	}
	texts, _ := f.sent(t)
	for _, text := range texts {
		if strings.HasPrefix(text, lookOnlyWarningStart) {
			t.Errorf("the thread got %q", text)
		}
	}
}
