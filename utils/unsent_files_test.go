package utils

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nairid/clients"
)

// uploadedIDs is the upload of a turn's files whose reply keeps none for later.
func uploadedIDs(t *testing.T, client *clients.AgentsApiClient, jobID string) ([]string, error) {
	t.Helper()
	files, err := UploadOutboundAttachments(client, NewUnsentFiles(t.TempDir(), client), jobID, "msg_1")
	return files.AttachmentIDs, err
}

func putOutboundFile(t *testing.T, jobID, name, content string) {
	t.Helper()
	dir := filepath.Join(os.Getenv("NAIRI_CONFIG_DIR"), "attachments", jobID)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestAFailedUploadIsKeptOnlyWhenItCanSucceedLater(t *testing.T) {
	for status, kept := range map[int]bool{
		http.StatusRequestTimeout: true, http.StatusTooManyRequests: true,
		http.StatusInternalServerError: true, http.StatusServiceUnavailable: true,
		0:                     true, // the connection is cut without an answer
		http.StatusBadRequest: false, http.StatusForbidden: false, http.StatusRequestEntityTooLarge: false,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Setenv("NAIRI_CONFIG_DIR", t.TempDir())
			putOutboundFile(t, "job_1", "report.txt", "content")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(status)
			}))
			defer server.Close()
			client := clients.NewAgentsApiClient("test-key", server.URL, "agent")
			dir := t.TempDir()

			files, err := UploadOutboundAttachments(client, NewUnsentFiles(dir, client), "job_1", "msg_1")
			if err != nil {
				t.Fatal(err)
			}
			if got := len(files.Unsent) == 1; got != kept {
				t.Errorf("kept = %v, want %v", got, kept)
			}
			if noted := strings.Contains(files.Notes, `"report.txt"`); noted == kept {
				t.Errorf("notes = %q with kept = %v", files.Notes, kept)
			}
			content, err := os.ReadFile(filepath.Join(dir, "msg_1", "0"))
			if kept && (err != nil || string(content) != "content") {
				t.Errorf("kept content = %q, %v", content, err)
			}
			if !kept && !os.IsNotExist(err) {
				t.Errorf("a refused file stayed on disk: %v", err)
			}
		})
	}
}

func TestFilesOverTheTotalLimitAreNotKept(t *testing.T) {
	t.Setenv("NAIRI_CONFIG_DIR", t.TempDir())
	putOutboundFile(t, "job_1", "report.txt", "content")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	client := clients.NewAgentsApiClient("test-key", server.URL, "agent")
	dir := t.TempDir()
	full := filepath.Join(dir, "msg_0")
	if err := os.Mkdir(full, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(full, "0"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(full, "0"), maxUnsentBytes); err != nil {
		t.Fatal(err)
	}

	files, err := UploadOutboundAttachments(client, NewUnsentFiles(dir, client), "job_1", "msg_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(files.Unsent) != 0 || !strings.Contains(files.Notes, errUnsentFilesFull.Error()) {
		t.Errorf("got %+v, want no kept file and a note", files)
	}
}

func TestRemoveLeftoversKeepsWaitingAndFreshFiles(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-2 * leftoverAge)
	for _, id := range []string{"msg_waiting", "msg_leftover", "msg_fresh"} {
		if err := os.Mkdir(filepath.Join(dir, id), 0700); err != nil {
			t.Fatal(err)
		}
		if id != "msg_fresh" {
			if err := os.Chtimes(filepath.Join(dir, id), old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	err := NewUnsentFiles(dir, nil).RemoveLeftovers(func(id string) bool { return id == "msg_waiting" })
	if err != nil {
		t.Fatal(err)
	}
	left, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(left) != 2 {
		t.Errorf("left %v, want the waiting and the fresh one", left)
	}
}

func TestAReplyIDCannotLeaveTheFolder(t *testing.T) {
	files := NewUnsentFiles(t.TempDir(), nil)
	for _, id := range []string{"", ".", "..", "../x", "a/b", "/etc"} {
		if err := files.Remove(id); err == nil {
			t.Errorf("Remove(%q) was accepted", id)
		}
	}
}
