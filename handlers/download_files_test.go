package handlers

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nairid/models"
)

func (p *agentProcess) giveFiles(id, jobID string, attachmentIDs ...string) {
	p.handler.HandleMessage(models.BaseMessage{Type: models.MessageTypeDownloadFiles, Payload: map[string]any{
		"request_id": id, "job_id": jobID, "attachment_ids": attachmentIDs,
	}})
}

func TestAnAgentGetsAFileInTheMiddleOfItsTurn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := newSlackBackend(t)
	p := bootSlackProcess(t, b)
	p.agent.onRun = func(context.Context, string) error {
		p.giveFiles("r1", "j1", "att_shared", "att_gone", "../att_shared")
		return nil
	}
	p.startWith(t, slackOffer())

	answers := b.answers["r1"]
	if len(answers) != 3 {
		t.Fatalf("answers = %+v", answers)
	}
	t.Cleanup(func() { _ = os.Remove(answers[0].File) })
	content, err := os.ReadFile(answers[0].File)
	if err != nil || string(content) != "shared" || answers[0].Error != "" {
		t.Errorf("answer = %+v, content = %q, %v", answers[0], content, err)
	}
	if folder := filepath.Dir(answers[0].File); !strings.HasSuffix(folder, filepath.Join("job_j1", "fetched")) {
		t.Errorf("folder = %q, want one in that of the job's other files", folder)
	}
	for _, refused := range answers[1:] {
		if refused.File != "" || refused.Error == "" {
			t.Errorf("answer = %+v, want only an error", refused)
		}
	}
	if b.checks[0].NewestFileMsAgo != nil {
		t.Error("a file the agent got must not count as one it sent")
	}
}

func TestAnUnknownJobGetsNoFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := newSlackBackend(t)
	p := bootSlackProcess(t, b)
	p.giveFiles("r1", "j_other", "att_shared")
	if answers := b.answers["r1"]; len(answers) != 1 || answers[0].Error == "" || answers[0].File != "" {
		t.Errorf("answers = %+v", answers)
	}
}
