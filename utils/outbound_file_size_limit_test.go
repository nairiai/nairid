//go:build !windows

package utils

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"nairid/clients"
	"nairid/internal/testsupport"
)

func mustMakeSparseFile(t *testing.T, path string, size int64) {
	t.Helper()
	mustWrite(t, path, "")
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
}

func TestOutboundAttachments_AFileOverTheLimitIsNotReadNorSent(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	logs := testsupport.CaptureLog(t)
	jobDir := filepath.Join(configDir, "attachments", "job_1")
	if err := os.MkdirAll(jobDir, 0755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(jobDir, "report.txt"), "the report")
	mustMakeSparseFile(t, filepath.Join(jobDir, "big.bin"), maxOutboundFileBytes+100)

	recorder, client := newUploadRecorder(t)
	ids, err := UploadOutboundAttachments(client, "job_1")
	if err != nil {
		t.Fatal(err)
	}
	if got := recorder.uploaded(); len(ids) != 1 || len(got) != 1 || got["report.txt"] != "the report" {
		t.Errorf("uploaded %d file(s) with ids %v, want only report.txt", len(got), ids)
	}
	// The size the log gives is the file's own, so the file was turned away before it was read.
	skipped := "Skipping outbound attachment big.bin: it has 52428900 bytes or more, and only files up to 52428800 bytes are uploaded"
	if logged := logs.String(); strings.Count(logged, skipped) != 1 {
		t.Errorf("the skip of big.bin is not logged once:\n%s", logged)
	}
}

func TestOutboundAttachments_AFileOfExactlyTheLimitIsSent(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	jobDir := filepath.Join(configDir, "attachments", "job_1")
	if err := os.MkdirAll(jobDir, 0755); err != nil {
		t.Fatal(err)
	}
	mustMakeSparseFile(t, filepath.Join(jobDir, "limit.bin"), maxOutboundFileBytes)

	recorder, client := newUploadRecorder(t)
	ids, err := UploadOutboundAttachments(client, "job_1")
	if err != nil {
		t.Fatal(err)
	}
	got := recorder.uploaded()
	if len(ids) != 1 || len(got) != 1 || len(got["limit.bin"]) != maxOutboundFileBytes || strings.Trim(got["limit.bin"], "\x00") != "" {
		t.Errorf("uploaded %d file(s) with ids %v and %d bytes of limit.bin, want all %d bytes", len(got), ids, len(got["limit.bin"]), maxOutboundFileBytes)
	}
}

type countingReader struct {
	r    io.Reader
	read int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.read += int64(n)
	return n, err
}

func TestUploadUpToLimit_AFileThatGrowsPastTheLimitAfterTheCheckIsNotReadPastItNorSent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "grows.bin")
	mustWrite(t, path, "small")
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	checked, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, maxOutboundFileBytes+100); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(server.Close)

	read := &countingReader{r: file}
	resp, err := uploadUpToLimit(clients.NewAgentsApiClient("test-key", server.URL, "test-agent"), "grows.bin", read, checked.Size())

	var tooLarge *fileTooLargeError
	if !errors.As(err, &tooLarge) {
		t.Errorf("upload gave %v, %v; want the file refused as too large", resp, err)
	}
	if read.read > maxOutboundFileBytes+1 {
		t.Errorf("read %d bytes of the file, more than the limit of %d", read.read, maxOutboundFileBytes)
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("%d request(s) were sent", n)
	}
}

// rawUploads stands in for the backend and keeps each upload request's headers and body as they came.
func rawUploads(t *testing.T) (*clients.AgentsApiClient, func() ([]http.Header, [][]byte)) {
	t.Helper()
	var mu sync.Mutex
	var headers []http.Header
	var bodies [][]byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		mu.Lock()
		headers = append(headers, r.Header.Clone())
		bodies = append(bodies, body)
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"attachment_id":"att_1"}`))
	}))
	t.Cleanup(server.Close)
	return clients.NewAgentsApiClient("test-key", server.URL, "test-agent"), func() ([]http.Header, [][]byte) {
		mu.Lock()
		defer mu.Unlock()
		return headers, bodies
	}
}

// A file within the limit reaches the backend in the same request as when the opened file was handed to the upload whole.
func TestOutboundAttachments_AFileWithinTheLimitIsSentByteForByteAsBefore(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	jobDir := filepath.Join(configDir, "attachments", "job_1")
	if err := os.MkdirAll(jobDir, 0755); err != nil {
		t.Fatal(err)
	}
	content := bytes.Repeat([]byte{0, 1, 2, 0xff, '\r', '\n', '-', '-'}, 300_000)
	for i := range 256 {
		content = append(content, byte(i))
	}
	path := filepath.Join(jobDir, "data file.bin")
	if err := os.WriteFile(path, content, 0644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = before.Close() }()
	beforeClient, beforeRequests := rawUploads(t)
	if _, err := beforeClient.UploadAttachment("data file.bin", before); err != nil {
		t.Fatal(err)
	}

	client, requests := rawUploads(t)
	if ids, err := UploadOutboundAttachments(client, "job_1"); err != nil || len(ids) != 1 {
		t.Fatalf("upload gave %v, %v", ids, err)
	}

	wantHeaders, wantBodies := beforeRequests()
	gotHeaders, gotBodies := requests()
	if len(gotBodies) != 1 || len(wantBodies) != 1 {
		t.Fatalf("%d request(s), want 1", len(gotBodies))
	}
	sameBoundary := func(header http.Header, body []byte) (string, []byte) {
		contentType := header.Get("Content-Type")
		boundary := strings.TrimPrefix(contentType, "multipart/form-data; boundary=")
		return strings.ReplaceAll(contentType, boundary, "B"), bytes.ReplaceAll(body, []byte(boundary), []byte("B"))
	}
	wantType, wantBody := sameBoundary(wantHeaders[0], wantBodies[0])
	gotType, gotBody := sameBoundary(gotHeaders[0], gotBodies[0])
	if gotType != wantType || !bytes.Equal(gotBody, wantBody) {
		t.Errorf("the request differs: content type %q, want %q; body of %d bytes, want %d", gotType, wantType, len(gotBody), len(wantBody))
	}
	if !bytes.Contains(gotBody, content) {
		t.Error("the body does not hold the file's bytes")
	}
	for _, name := range []string{"Authorization", "X-Agent-Id"} {
		if gotHeaders[0].Get(name) != wantHeaders[0].Get(name) {
			t.Errorf("header %s differs", name)
		}
	}
}
