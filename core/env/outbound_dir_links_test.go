//go:build !windows

package env

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func mustWriteFile(t *testing.T, path, content string, perm os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
}

func requireRealGroupWritableFolder(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Type() != os.ModeDir || info.Mode().Perm() != 0775 {
		t.Errorf("%s is %v, want a real folder with 0775", path, info.Mode())
	}
}

// A job folder that is a link, a file or a FIFO is replaced by a real folder, and what a link points to is untouched.
func TestGetOutboundAttachmentsDir_AJobFolderThatIsNotAFolderIsReplacedAndItsTargetIsUntouched(t *testing.T) {
	elsewhere := t.TempDir()
	targetFile := filepath.Join(elsewhere, "notes.txt")
	mustWriteFile(t, targetFile, "kept", 0600)
	if err := os.Chmod(elsewhere, 0700); err != nil {
		t.Fatal(err)
	}
	entries := map[string]func(t *testing.T, configDir, jobDir string){
		"link to a folder elsewhere": func(t *testing.T, _, jobDir string) { mustLink(t, elsewhere, jobDir) },
		"link to a file elsewhere":   func(t *testing.T, _, jobDir string) { mustLink(t, targetFile, jobDir) },
		"link to the config folder":  func(t *testing.T, configDir, jobDir string) { mustLink(t, configDir, jobDir) },
		"relative link upwards":      func(t *testing.T, _, jobDir string) { mustLink(t, "..", jobDir) },
		"dangling link":              func(t *testing.T, _, jobDir string) { mustLink(t, filepath.Join(elsewhere, "gone"), jobDir) },
		"regular file":               func(t *testing.T, _, jobDir string) { mustWriteFile(t, jobDir, "x", 0644) },
		"fifo": func(t *testing.T, _, jobDir string) {
			if err := syscall.Mkfifo(jobDir, 0644); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, makeEntry := range entries {
		t.Run(name, func(t *testing.T) {
			configDir := t.TempDir()
			t.Setenv("NAIRI_CONFIG_DIR", configDir)
			if err := os.Chmod(configDir, 0700); err != nil {
				t.Fatal(err)
			}
			mustWriteFile(t, filepath.Join(configDir, "settings.txt"), "kept", 0600)
			if err := os.Mkdir(filepath.Join(configDir, "attachments"), 0775); err != nil {
				t.Fatal(err)
			}
			jobDir := filepath.Join(configDir, "attachments", "job_1")
			makeEntry(t, configDir, jobDir)

			dir, err := GetOutboundAttachmentsDir("job_1")
			if err != nil || dir != jobDir {
				t.Fatalf("got %q, %v; want %q", dir, err, jobDir)
			}
			requireRealGroupWritableFolder(t, jobDir)
			if entries, _ := os.ReadDir(jobDir); len(entries) != 0 {
				t.Errorf("the fresh job folder holds %v", entries)
			}

			for path, perm := range map[string]os.FileMode{elsewhere: 0700, targetFile: 0600, configDir: 0700, filepath.Join(configDir, "settings.txt"): 0600} {
				if info, err := os.Stat(path); err != nil || info.Mode().Perm() != perm {
					t.Errorf("%s changed: %v, %v", path, info, err)
				}
			}
			for _, path := range []string{targetFile, filepath.Join(configDir, "settings.txt")} {
				if content, err := os.ReadFile(path); err != nil || string(content) != "kept" {
					t.Errorf("%s changed: %q, %v", path, content, err)
				}
			}
		})
	}
}

func TestGetOutboundAttachmentsDir_AnExistingJobFolderKeepsItsFiles(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	jobDir := filepath.Join(configDir, "attachments", "job_1")
	if err := os.MkdirAll(jobDir, 0700); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(jobDir, "report.txt"), "the report", 0644)

	if _, err := GetOutboundAttachmentsDir("job_1"); err != nil {
		t.Fatal(err)
	}
	requireRealGroupWritableFolder(t, jobDir)
	requireRealGroupWritableFolder(t, filepath.Join(configDir, "attachments"))
	if content, err := os.ReadFile(filepath.Join(jobDir, "report.txt")); err != nil || string(content) != "the report" {
		t.Errorf("the job folder lost its file: %q, %v", content, err)
	}
}

// A customer may keep the config or attachments folder elsewhere behind a link; it still works.
func TestGetOutboundAttachmentsDir_AnAttachmentsFolderKeptElsewhereStillWorks(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	elsewhere := t.TempDir()
	mustLink(t, elsewhere, filepath.Join(configDir, "attachments"))

	dir, err := GetOutboundAttachmentsDir("job_1")
	if want := filepath.Join(configDir, "attachments", "job_1"); err != nil || dir != want {
		t.Fatalf("got %q, %v; want %q", dir, err, want)
	}
	requireRealGroupWritableFolder(t, filepath.Join(elsewhere, "job_1"))
	requireRealGroupWritableFolder(t, elsewhere)
}

func mustLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}
