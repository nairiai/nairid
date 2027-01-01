//go:build !windows

package utils

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nairid/clients"
	"nairid/core/env"
	"nairid/models"
)

func requestFromFolder(
	t *testing.T, client *clients.AgentsApiClient, request models.UploadFilesPayload, content map[string]string,
) []models.UploadedFile {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	request.JobID = "j1"
	dir, err := env.GetOutboundAttachmentsDir(request.JobID)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range content {
		mustWrite(t, filepath.Join(dir, name), text)
		request.Files = append(request.Files, name)
	}
	answers, err := UploadRequestedFiles(context.Background(), client, &RequestedFiles{}, request)
	if err != nil {
		t.Fatal(err)
	}
	return answers
}

func TestRequestedFilesThatAreTooLargeTogetherAreNotUploaded(t *testing.T) {
	recorder, client := newUploadRecorder(t)
	files := map[string]string{"a": strings.Repeat("a", 60), "b": strings.Repeat("b", 60)}
	answers := requestFromFolder(t, client, models.UploadFilesPayload{MaxBytes: 100, TimeoutMs: 10_000}, files)
	if len(answers) != 1 || !strings.Contains(answers[0].Error, "Leave them in your attachments folder") {
		t.Errorf("answers = %+v", answers)
	}
	if len(recorder.uploaded()) != 0 {
		t.Errorf("uploaded %v", recorder.uploaded())
	}
	answers = requestFromFolder(t, client, models.UploadFilesPayload{MaxBytes: 120, TimeoutMs: 10_000}, files)
	if len(answers) != 2 || len(recorder.uploaded()) != 2 {
		t.Errorf("at the limit: answers = %+v", answers)
	}
}

func TestASlowUploadOfARequestedFileIsCancelled(t *testing.T) {
	cancelled := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(1 << 20) // a cancelled request is noticed only once its body was read
		<-r.Context().Done()
		close(cancelled)
	}))
	t.Cleanup(server.Close)
	client := clients.NewAgentsApiClient("key", server.URL, "agent")
	answers := requestFromFolder(t, client, models.UploadFilesPayload{MaxBytes: 100, TimeoutMs: 50}, map[string]string{"a": "a"})
	if len(answers) != 1 || !strings.Contains(answers[0].Error, "took too long and was stopped") {
		t.Errorf("answers = %+v", answers)
	}
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Error("the upload goes on")
	}
}
