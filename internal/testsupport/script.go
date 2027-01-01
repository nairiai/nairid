package testsupport

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nairid/core/env"
)

const (
	scriptShebang    = "#!/bin/sh\n"
	scriptTextSuffix = ".script"
	// scriptRunner runs the text kept next to the name it was started by, with its arguments, as /bin/sh runs
	// that text from a file of its own.
	scriptRunner = scriptShebang + ". \"$0" + scriptTextSuffix + "\"\n"
)

// sharedDir holds what the tests of one test binary share, and gitPath is the git on PATH before any test
// put a fake one first. Both are set by Main.
var sharedDir, gitPath string

// Main runs the tests of a package, with a folder for what its tests share, and removes the folder after.
func Main(m *testing.M) {
	dir, err := os.MkdirTemp("", "nairid-tests-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if gitPath, err = exec.LookPath("git"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(filepath.Join(dir, "run"), []byte(scriptRunner), 0o555); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	sharedDir = dir
	// The real folder is one for the whole machine, and a clean-up under test would remove a real nairid's files.
	env.AttachmentsDir = env.RenamedDir{
		Old: filepath.Join(dir, "old", "attachments"), New: filepath.Join(dir, "new", "attachments"),
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// WriteScript puts a /bin/sh script at path that runs as script written there with mode 0755 runs. macOS
// checks each new executable file the first time it runs, which takes a fifth of a second or more. So in a
// package whose TestMain calls Main, path is a link to one runner that every script shares, and script is
// kept next to it. Where no link can be made, script is written at path.
func WriteScript(t testing.TB, path, script string) {
	t.Helper()
	if !strings.HasPrefix(script, scriptShebang) {
		t.Fatalf("WriteScript %s: the script must start with %q", path, scriptShebang)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if sharedDir != "" {
		if err := os.WriteFile(path+scriptTextSuffix, []byte(script), 0o644); err != nil {
			t.Fatal(err)
		}
		if os.Link(filepath.Join(sharedDir, "run"), path) == nil {
			return
		}
	}
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}
