//go:build !windows

package utils

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"nairid/clients"
	"nairid/internal/testsupport"
)

const outsideSecret = "outside the folder"

// uploadRecorder stands in for the backend and keeps the name and content of each uploaded file.
type uploadRecorder struct {
	mu    sync.Mutex
	files map[string]string
}

func newUploadRecorder(t *testing.T) (*uploadRecorder, *clients.AgentsApiClient) {
	t.Helper()
	recorder := &uploadRecorder{files: map[string]string{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Errorf("read upload: %v", err)
			return
		}
		content, _ := io.ReadAll(file)
		recorder.mu.Lock()
		recorder.files[header.Filename] = string(content)
		count := len(recorder.files)
		recorder.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"attachment_id": fmt.Sprintf("att_%d", count)})
	}))
	t.Cleanup(server.Close)
	return recorder, clients.NewAgentsApiClient("test-key", server.URL, "test-agent")
}

func (r *uploadRecorder) uploaded() map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.files)
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func TestOutboundAttachments_OnlyRegularFilesAreUploaded(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	logs := testsupport.CaptureLog(t)
	outside := filepath.Join(configDir, "outside.txt")
	mustWrite(t, outside, outsideSecret)
	jobDir := filepath.Join(configDir, "attachments", "job_1")
	if err := os.MkdirAll(filepath.Join(jobDir, "subdir"), 0755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(jobDir, "report.txt"), "the report")
	mustSymlink(t, outside, filepath.Join(jobDir, "link-outside.txt"))
	mustSymlink(t, "report.txt", filepath.Join(jobDir, "link-inside.txt"))
	mustSymlink(t, filepath.Join(jobDir, "gone.txt"), filepath.Join(jobDir, "link-dangling.txt"))
	if err := syscall.Mkfifo(filepath.Join(jobDir, "pipe"), 0644); err != nil {
		t.Fatal(err)
	}

	files, err := ScanOutboundAttachments("job_1")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(jobDir, "report.txt")}; !slices.Equal(files, want) {
		t.Errorf("scan found %q, want %q", files, want)
	}
	recorder, client := newUploadRecorder(t)
	ids, err := UploadOutboundAttachments(client, "job_1")
	if err != nil {
		t.Fatal(err)
	}
	if got := recorder.uploaded(); len(ids) != 1 || len(got) != 1 || got["report.txt"] != "the report" {
		t.Errorf("uploaded %v with ids %v, want only report.txt", got, ids)
	}

	logged := logs.String()
	for _, name := range []string{"link-outside.txt", "link-inside.txt", "link-dangling.txt", "pipe"} {
		if strings.Count(logged, "Skipping outbound attachment "+name+": only regular files") != 1 {
			t.Errorf("the skip of %s is not logged once:\n%s", name, logged)
		}
	}
	if strings.Contains(logged, outside) || strings.Contains(logged, outsideSecret) {
		t.Errorf("the log names a link's target or its content:\n%s", logged)
	}
}

// A job folder that is a link is replaced by a real folder: nothing is read from its target, and the target is untouched.
func TestOutboundAttachments_NothingIsReadFromAFolderThatIsALink(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	elsewhere := t.TempDir()
	secret := filepath.Join(elsewhere, "secret.txt")
	mustWrite(t, secret, outsideSecret)
	if err := os.Chmod(elsewhere, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(configDir, "attachments"), 0755); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(configDir, "attachments", "job_1")
	mustSymlink(t, elsewhere, linked)

	if files, err := ScanOutboundAttachments("job_1"); len(files) != 0 {
		t.Errorf("scan of a linked folder gave %q, %v", files, err)
	}
	if err := os.Remove(linked); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, elsewhere, linked)
	recorder, client := newUploadRecorder(t)
	if ids, err := UploadOutboundAttachments(client, "job_1"); len(ids) != 0 {
		t.Errorf("upload from a linked folder gave %v, %v", ids, err)
	}
	if got := recorder.uploaded(); len(got) != 0 {
		t.Errorf("uploaded %v from a linked folder", got)
	}

	if info, err := os.Lstat(linked); err != nil || info.Mode().Type() != os.ModeDir {
		t.Errorf("the job folder is not a real folder: %v, %v", info, err)
	}
	if content, err := os.ReadFile(secret); err != nil || string(content) != outsideSecret {
		t.Errorf("the link's target changed: %q, %v", content, err)
	}
	if info, err := os.Stat(elsewhere); err != nil || info.Mode().Perm() != 0700 {
		t.Errorf("the link's target folder changed: %v, %v", info, err)
	}
}

// A file with more than one link is skipped and logged by name; clearing removes only its name in the folder.
func TestOutboundAttachments_AHardLinkedFileIsNotUploaded(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	logs := testsupport.CaptureLog(t)
	outsideFile := filepath.Join(t.TempDir(), "outside.txt")
	mustWrite(t, outsideFile, outsideSecret)
	jobDir := filepath.Join(configDir, "attachments", "job_1")
	if err := os.MkdirAll(jobDir, 0755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(jobDir, "report.txt"), "the report")
	if err := os.Link(outsideFile, filepath.Join(jobDir, "notes.txt")); err != nil {
		t.Fatal(err)
	}

	files, err := ScanOutboundAttachments("job_1")
	if want := []string{filepath.Join(jobDir, "report.txt")}; err != nil || !slices.Equal(files, want) {
		t.Errorf("scan found %q, %v; want %q", files, err, want)
	}
	recorder, client := newUploadRecorder(t)
	if ids, err := UploadOutboundAttachments(client, "job_1"); err != nil || len(ids) != 1 {
		t.Errorf("upload gave %v, %v", ids, err)
	}
	if got := recorder.uploaded(); len(got) != 1 || got["report.txt"] != "the report" {
		t.Errorf("uploaded %v, want only report.txt", got)
	}
	logged := logs.String()
	if strings.Count(logged, "Skipping outbound attachment notes.txt: only regular files") != 1 {
		t.Errorf("the skip of notes.txt is not logged once:\n%s", logged)
	}
	if strings.Contains(logged, outsideFile) || strings.Contains(logged, outsideSecret) {
		t.Errorf("the log names the other name or the content:\n%s", logged)
	}

	if err := ClearOutboundAttachments("job_1"); err != nil {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(outsideFile); err != nil || string(content) != outsideSecret {
		t.Errorf("the clear changed the file's other name: %q, %v", content, err)
	}
}

// A file that gains a second name after it was checked is not read.
func TestOpenSameRegularFile_RefusesAFileThatGotASecondNameAfterTheCheck(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "a.txt"), "checked")
	folder, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = folder.Close() }()
	checked, err := folder.Lstat("a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(dir, "a.txt"), filepath.Join(t.TempDir(), "second-name.txt")); err != nil {
		t.Fatal(err)
	}

	file, err := openSameRegularFile(folder, "a.txt", checked)
	if file != nil {
		_ = file.Close()
	}
	if err == nil {
		t.Error("opened a file with a second name")
	}
}

// Clearing removes links themselves and never what they point to; sub-folders stay, as before.
func TestClearOutboundAttachments_RemovesLinksButNotTheirTargets(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	elsewhere := t.TempDir()
	outsideFile := filepath.Join(elsewhere, "outside.txt")
	mustWrite(t, outsideFile, outsideSecret)
	jobDir := filepath.Join(configDir, "attachments", "job_1")
	if err := os.MkdirAll(filepath.Join(jobDir, "subdir"), 0755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(jobDir, "report.txt"), "the report")
	mustSymlink(t, outsideFile, filepath.Join(jobDir, "link-to-file"))
	mustSymlink(t, elsewhere, filepath.Join(jobDir, "link-to-folder"))
	if err := syscall.Mkfifo(filepath.Join(jobDir, "pipe"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := ClearOutboundAttachments("job_1"); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(jobDir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "subdir" {
		t.Errorf("after the clear the job folder holds %v (err %v), want only subdir", entries, err)
	}
	if content, err := os.ReadFile(outsideFile); err != nil || string(content) != outsideSecret {
		t.Errorf("a link's target changed: %q, %v", content, err)
	}
}

// The clear stays in the folder it opened: a link put in the folder's place after the open makes nothing elsewhere go.
func TestRemoveAllButFolders_StaysInTheOpenedFolderWhenALinkTakesItsPlace(t *testing.T) {
	elsewhere := t.TempDir()
	outsideFile := filepath.Join(elsewhere, "report.txt")
	mustWrite(t, outsideFile, outsideSecret)
	jobDir := filepath.Join(t.TempDir(), "job_1")
	if err := os.Mkdir(jobDir, 0755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(jobDir, "report.txt"), "the report")
	folder, err := os.OpenRoot(jobDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = folder.Close() }()
	if err := os.Rename(jobDir, jobDir+".moved"); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, elsewhere, jobDir)

	if err := removeAllButFolders(folder); err != nil {
		t.Fatal(err)
	}

	if content, err := os.ReadFile(outsideFile); err != nil || string(content) != outsideSecret {
		t.Errorf("the clear reached the link's target: %q, %v", content, err)
	}
	if _, err := os.Stat(filepath.Join(jobDir+".moved", "report.txt")); !os.IsNotExist(err) {
		t.Errorf("the opened folder was not cleared: %v", err)
	}
}

// A job folder swapped for a link while its files are uploaded makes the clear remove nothing the link points to.
func TestClearOutboundAttachments_AFolderSwappedForALinkDuringTheUploadRemovesNothingElsewhere(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	elsewhere := t.TempDir()
	outsideFile := filepath.Join(elsewhere, "outside.txt")
	mustWrite(t, outsideFile, outsideSecret)
	jobDir := filepath.Join(configDir, "attachments", "job_1")
	if err := os.MkdirAll(jobDir, 0755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(jobDir, "report.txt"), "the report")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := os.Rename(jobDir, jobDir+".moved"); err != nil {
			t.Errorf("move the folder: %v", err)
		}
		if err := os.Symlink(elsewhere, jobDir); err != nil {
			t.Errorf("link the folder: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"attachment_id": "att_1"})
	}))
	t.Cleanup(server.Close)
	client := clients.NewAgentsApiClient("test-key", server.URL, "test-agent")

	if ids, err := UploadOutboundAttachments(client, "job_1"); err != nil || len(ids) != 1 {
		t.Fatalf("upload gave %v, %v", ids, err)
	}
	if err := ClearOutboundAttachments("job_1"); err != nil {
		t.Fatal(err)
	}

	if content, err := os.ReadFile(outsideFile); err != nil || string(content) != outsideSecret {
		t.Errorf("the clear reached the link's target: %q, %v", content, err)
	}
	if info, err := os.Lstat(jobDir); err != nil || info.Mode().Type() != os.ModeDir {
		t.Errorf("the job folder is not a real folder after the clear: %v, %v", info, err)
	}
}

func TestOutboundAttachments_AJobIDThatIsNotAPlainNameReadsAndClearsNothing(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	mustWrite(t, filepath.Join(configDir, "settings.txt"), outsideSecret)
	if err := os.MkdirAll(filepath.Join(configDir, "attachments", "nested", "job_1"), 0755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(configDir, "attachments", "nested", "job_1", "report.txt"), "the report")

	recorder, client := newUploadRecorder(t)
	for _, jobID := range []string{"..", filepath.Join("nested", "job_1"), ""} {
		if files, err := ScanOutboundAttachments(jobID); err == nil || len(files) != 0 {
			t.Errorf("scan of job ID %q gave %q, %v", jobID, files, err)
		}
		if ids, err := UploadOutboundAttachments(client, jobID); err == nil || len(ids) != 0 {
			t.Errorf("upload for job ID %q gave %v, %v", jobID, ids, err)
		}
		if err := ClearOutboundAttachments(jobID); err == nil {
			t.Errorf("clear for job ID %q gave no error", jobID)
		}
	}
	if got := recorder.uploaded(); len(got) != 0 {
		t.Errorf("uploaded %v", got)
	}
	for _, kept := range []string{filepath.Join(configDir, "settings.txt"), filepath.Join(configDir, "attachments", "nested", "job_1", "report.txt")} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("%s is gone: %v", kept, err)
		}
	}
}

// A file checked as regular and then replaced before the open is not read, and a FIFO does not block the open.
func TestOpenSameRegularFile_RefusesWhatWasPutInPlaceOfTheCheckedFile(t *testing.T) {
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "outside.txt")
	mustWrite(t, outside, outsideSecret)
	replacements := map[string]func(path string) error{
		"link to a file outside": func(path string) error { return os.Symlink(outside, path) },
		"link to a file inside":  func(path string) error { return os.Symlink("other.txt", path) },
		"other regular file":     func(path string) error { return os.WriteFile(path, []byte("new"), 0644) },
		"fifo":                   func(path string) error { return syscall.Mkfifo(path, 0644) },
	}
	for name, replace := range replacements {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, "other.txt"), "other")
			path := filepath.Join(dir, "a.txt")
			mustWrite(t, path, "checked")
			folder, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = folder.Close() }()
			checked, err := folder.Lstat("a.txt")
			if err != nil {
				t.Fatal(err)
			}
			// Moved aside, not removed: a removed file's inode number could be given to the replacement.
			if err := os.Rename(path, filepath.Join(t.TempDir(), "checked.txt")); err != nil {
				t.Fatal(err)
			}
			if err := replace(path); err != nil {
				t.Fatal(err)
			}

			done := make(chan error, 1)
			go func() {
				file, err := openSameRegularFile(folder, "a.txt", checked)
				if file != nil {
					_ = file.Close()
				}
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Error("opened what was put in place of the checked file")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the open blocked")
			}
		})
	}

	t.Run("the checked file itself", func(t *testing.T) {
		dir := t.TempDir()
		mustWrite(t, filepath.Join(dir, "a.txt"), "checked")
		folder, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = folder.Close() }()
		checked, err := folder.Lstat("a.txt")
		if err != nil {
			t.Fatal(err)
		}
		file, err := openSameRegularFile(folder, "a.txt", checked)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = file.Close() }()
		if content, _ := io.ReadAll(file); string(content) != "checked" {
			t.Errorf("read %q", content)
		}
	})
}

// A folder checked as a real folder and then replaced before the open is not opened, and a FIFO does not block the open.
func TestOpenSameFolder_RefusesWhatWasPutInPlaceOfTheCheckedFolder(t *testing.T) {
	elsewhere := t.TempDir()
	mustWrite(t, filepath.Join(elsewhere, "outside.txt"), outsideSecret)
	fifoElsewhere := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(fifoElsewhere, 0644); err != nil {
		t.Fatal(err)
	}
	replacements := map[string]func(path string) error{
		"fifo":              func(path string) error { return syscall.Mkfifo(path, 0644) },
		"link to a fifo":    func(path string) error { return os.Symlink(fifoElsewhere, path) },
		"link to a folder":  func(path string) error { return os.Symlink(elsewhere, path) },
		"other real folder": func(path string) error { return os.Mkdir(path, 0755) },
	}
	for name, replace := range replacements {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "job_1")
			if err := os.Mkdir(dir, 0755); err != nil {
				t.Fatal(err)
			}
			checked, err := os.Lstat(dir)
			if err != nil {
				t.Fatal(err)
			}
			// Moved aside, not removed: a removed folder's inode number could be given to the replacement.
			if err := os.Rename(dir, filepath.Join(t.TempDir(), "checked")); err != nil {
				t.Fatal(err)
			}
			if err := replace(dir); err != nil {
				t.Fatal(err)
			}

			done := make(chan error, 1)
			go func() {
				folder, err := openSameFolder(dir, checked)
				if folder != nil {
					_ = folder.Close()
				}
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Error("opened what was put in place of the checked folder")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the open blocked")
			}
		})
	}

	t.Run("the checked folder itself", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "job_1")
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
		mustWrite(t, filepath.Join(dir, "report.txt"), "the report")
		checked, err := os.Lstat(dir)
		if err != nil {
			t.Fatal(err)
		}
		folder, err := openSameFolder(dir, checked)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = folder.Close() }()
		if names, _, err := regularFileNames(folder); err != nil || !slices.Equal(names, []string{"report.txt"}) {
			t.Errorf("listed %q, %v", names, err)
		}
	})
}

// A FIFO in the folder, and a FIFO put in place of a listed file before its upload, are skipped and logged by name
// without blocking the turn's upload, and the other files are still uploaded.
func TestOutboundAttachments_AFifoIsSkippedWithoutBlockingTheUpload(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	logs := testsupport.CaptureLog(t)
	jobDir := filepath.Join(configDir, "attachments", "job_1")
	if err := os.MkdirAll(jobDir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		mustWrite(t, filepath.Join(jobDir, name), "file "+name)
	}
	if err := syscall.Mkfifo(filepath.Join(jobDir, "pipe"), 0644); err != nil {
		t.Fatal(err)
	}
	aside := t.TempDir()

	var mu sync.Mutex
	uploaded := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Errorf("read upload: %v", err)
			return
		}
		content, _ := io.ReadAll(file)
		mu.Lock()
		uploaded[header.Filename] = string(content)
		mu.Unlock()
		if header.Filename == "a.txt" {
			listed := filepath.Join(jobDir, "b.txt")
			if err := os.Rename(listed, filepath.Join(aside, "b.txt")); err != nil {
				t.Errorf("move b.txt aside: %v", err)
			}
			if err := syscall.Mkfifo(listed, 0644); err != nil {
				t.Errorf("put a FIFO in place of b.txt: %v", err)
			}
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"attachment_id": "att_" + header.Filename})
	}))
	t.Cleanup(server.Close)
	client := clients.NewAgentsApiClient("test-key", server.URL, "test-agent")

	done := make(chan []string, 1)
	go func() {
		if _, err := ScanOutboundAttachments("job_1"); err != nil {
			t.Errorf("scan: %v", err)
		}
		ids, err := UploadOutboundAttachments(client, "job_1")
		if err != nil {
			t.Errorf("upload: %v", err)
		}
		done <- ids
	}()
	var ids []string
	select {
	case ids = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the upload blocked")
	}

	mu.Lock()
	defer mu.Unlock()
	if want := map[string]string{"a.txt": "file a.txt", "c.txt": "file c.txt"}; len(ids) != 2 || !maps.Equal(uploaded, want) {
		t.Errorf("uploaded %v with ids %v, want %v", uploaded, ids, want)
	}
	logged := logs.String()
	if strings.Count(logged, "Skipping outbound attachment pipe: only regular files") != 1 {
		t.Errorf("the skip of pipe is not logged once:\n%s", logged)
	}
	if !strings.Contains(logged, "Failed to upload outbound attachment b.txt: not a regular file") {
		t.Errorf("the skip of b.txt is not logged:\n%s", logged)
	}
}
