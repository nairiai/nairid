package handlers

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"nairid/core/env"
	"nairid/models"
)

func (p *agentProcess) requestFiles(id, jobID string, files ...string) {
	// As it comes off the socket: a map, not the struct.
	p.handler.HandleMessage(models.BaseMessage{Type: models.MessageTypeUploadFiles, Payload: map[string]any{
		"request_id": id, "job_id": jobID, "files": files, "max_bytes": 100, "timeout_ms": 10_000,
	}})
}

func TestTheBackendGetsFilesInTheMiddleOfATurn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := newSlackBackend(t)
	p := bootSlackProcess(t, b)
	p.agent.onRun = func(context.Context, string) error {
		dir, err := env.GetOutboundAttachmentsDir("j1")
		if err != nil {
			return err
		}
		outside := filepath.Join(t.TempDir(), "secret.txt")
		for path, content := range map[string]string{
			filepath.Join(dir, "a.txt"): "a", filepath.Join(dir, "b.txt"): "b", filepath.Join(dir, "empty.txt"): "", outside: "no",
		} {
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				return err
			}
		}
		if err := os.Symlink(outside, filepath.Join(dir, "link.txt")); err != nil {
			return err
		}
		p.requestFiles("r1", "j1", "a.txt", filepath.Join(dir, "b.txt"), "gone.txt", "empty.txt", "link.txt", outside,
			"../j1/a.txt", "..")
		return nil
	}
	p.startWith(t, slackOffer())

	got := map[string]string{}
	for i, file := range b.answers["r1"] {
		if i < 2 {
			got[filepath.Base(file.File)] = file.AttachmentID
			continue
		}
		if file.AttachmentID != "" || file.Error == "" {
			t.Errorf("%s was not refused: %+v", file.File, file)
		}
	}
	if want := map[string]string{"a.txt": "att_a.txt", "b.txt": "att_b.txt"}; !reflect.DeepEqual(got, want) || len(b.answers["r1"]) != 8 {
		t.Fatalf("answers = %+v", b.answers["r1"])
	}
	if b.checks[0].NewestFileMsAgo == nil {
		t.Error("empty.txt was not sent, so it still counts")
	}
}

func TestARequestedFileIsNoAnswerUnlessSavedAgain(t *testing.T) {
	for name, savedAgain := range map[string]bool{"sent": false, "saved again": true} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			b := newSlackBackend(t)
			p := bootSlackProcess(t, b)
			p.agent.onRun = func(context.Context, string) error {
				dir, err := env.GetOutboundAttachmentsDir("j1")
				if err != nil {
					return err
				}
				path := filepath.Join(dir, "a.txt")
				if err := os.WriteFile(path, []byte("a"), 0o600); err != nil {
					return err
				}
				p.requestFiles("r1", "j1", "a.txt")
				if savedAgain {
					time.Sleep(20 * time.Millisecond)
					return os.WriteFile(path, []byte("new"), 0o600)
				}
				return nil
			}
			p.startWith(t, slackOffer())
			if counts := b.checks[0].NewestFileMsAgo != nil; counts != savedAgain {
				t.Errorf("the file counts as an answer: %t, want %t", counts, savedAgain)
			}
			if len(b.uploads) != 2 {
				t.Errorf("uploads = %v: the backend, which knows what it posted, decides at the end of the turn", b.uploads)
			}
		})
	}
}

func TestFilesOfAnUnknownJobAreRefusedAtOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := newSlackBackend(t)
	p := bootSlackProcess(t, b)
	p.requestFiles("r1", "j_other", "a.txt")
	if answers := b.answers["r1"]; len(answers) != 1 || answers[0].Error == "" {
		t.Errorf("answers = %+v", answers)
	}
}
