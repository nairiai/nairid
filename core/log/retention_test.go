package log

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeAgedFile(t *testing.T, dir, name string, age time.Duration) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	modTime := time.Now().Add(-age)
	if err := os.Chtimes(path, modTime, modTime); err != nil {
		t.Fatal(err)
	}
	return path
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// A daemon that keeps running must not grow its log directory forever: starting a new file drops its
// own files past the retention window and nothing else.
func TestRotatingWriterRemovesOnlyItsExpiredFiles(t *testing.T) {
	dir := t.TempDir()
	day := 24 * time.Hour
	expired := writeAgedFile(t, dir, "eksecd-20200101-000000.log", 4*day)
	recent := writeAgedFile(t, dir, "eksecd-20200104-000000.log", 2*day)
	session := writeAgedFile(t, dir, "claude-session-20200101-000000.log", 4*day)
	other := writeAgedFile(t, dir, "notes.txt", 4*day)

	rw, err := NewRotatingWriter(RotatingWriterConfig{
		LogDir: dir, FilePrefix: "eksecd", Stdout: io.Discard, RetentionDays: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rw.Close() }()

	if exists(expired) {
		t.Error("expired daemon log was kept")
	}
	for _, kept := range []string{recent, session, other, rw.GetCurrentLogPath()} {
		if !exists(kept) {
			t.Errorf("%s was removed", filepath.Base(kept))
		}
	}
}
