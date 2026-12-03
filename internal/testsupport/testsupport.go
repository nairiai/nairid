package testsupport

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"nairid/core/log"
)

// InstallFakeCLI puts an executable called name first on PATH that exits 0 without output.
func InstallFakeCLI(t *testing.T, name string) {
	t.Helper()
	dir := t.TempDir()
	WriteScript(t, filepath.Join(dir, name), "#!/bin/sh\nexit 0\n")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// InstallArgvRecordingCLI is InstallFakeCLI for a CLI that writes down its arguments, one per line.
// The returned func reads the arguments of the last run.
func InstallArgvRecordingCLI(t *testing.T, name string) func() []string {
	t.Helper()
	dir := t.TempDir()
	argvFile := filepath.Join(dir, "argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + argvFile + "'\n"
	WriteScript(t, filepath.Join(dir, name), script)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() []string {
		t.Helper()
		data, err := os.ReadFile(argvFile)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
}

type LogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *LogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *LogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// CaptureLog routes every log line to the returned buffer until the test ends.
func CaptureLog(t *testing.T) *LogBuffer {
	t.Helper()
	logs := &LogBuffer{}
	log.SetWriterWithLevel(logs, slog.LevelDebug)
	t.Cleanup(func() { log.SetWriterWithLevel(os.Stdout, slog.LevelError+1) })
	return logs
}
