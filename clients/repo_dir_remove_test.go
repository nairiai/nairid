//go:build !windows

package clients

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// resolvedTempDir has no link in its path: on macOS t.TempDir() is reached through /var.
func resolvedTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeTestFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// jobFolderWithLinksOut is dir/job_1 holding work and a link out, and dir/job_2, a link out itself.
func jobFolderWithLinksOut(t *testing.T) (dir, outsideFile string) {
	t.Helper()
	dir, outside := resolvedTempDir(t), resolvedTempDir(t)
	outsideFile = filepath.Join(outside, "keep.txt")
	writeTestFile(t, outsideFile)
	writeTestFile(t, filepath.Join(dir, "job_1", "acme", "api", "work.txt"))
	for _, link := range []string{filepath.Join(dir, "job_1", "acme", "escape"), filepath.Join(dir, "job_2")} {
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
	}
	return dir, outsideFile
}

func TestRemoveRepoDirIn_RemovesOnlyInsideTheFolder(t *testing.T) {
	t.Setenv("AGENT_EXEC_USER", "")
	dir, outsideFile := jobFolderWithLinksOut(t)

	for _, name := range []string{"job_1", "job_2"} {
		if err := RemoveRepoDirIn(dir, name); err != nil {
			t.Fatalf("RemoveRepoDirIn(%s): %v", name, err)
		}
		if exists(filepath.Join(dir, name)) {
			t.Errorf("%s is still there", name)
		}
	}
	if !exists(outsideFile) {
		t.Error("a file outside the folder was removed through a link")
	}
}

func TestRemoveRepoDirIn_RefusesAFolderReachedThroughALink(t *testing.T) {
	t.Setenv("AGENT_EXEC_USER", "")
	target := resolvedTempDir(t)
	kept := filepath.Join(target, "job_1", "keep.txt")
	writeTestFile(t, kept)
	link := filepath.Join(resolvedTempDir(t), "root")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	if err := RemoveRepoDirIn(link, "job_1"); err == nil {
		t.Error("RemoveRepoDirIn through a linked folder succeeded, want it refused")
	}
	if !exists(kept) {
		t.Error("a folder behind a link was removed")
	}
}

func TestRemoveRepoDirIn_RefusesWhatIsNotOneNameInAFolder(t *testing.T) {
	t.Setenv("AGENT_EXEC_USER", "")
	dir := resolvedTempDir(t)
	kept := filepath.Join(dir, "job_1", "keep.txt")
	writeTestFile(t, kept)

	for _, call := range [][2]string{
		{dir, ""}, {dir, "."}, {dir, ".."}, {dir, "job_1/keep.txt"}, {dir, `job_1\x`},
		{"relative", "job_1"}, {dir + "/", "job_1"}, {dir + "/job_1/..", "job_1"},
	} {
		if err := RemoveRepoDirIn(call[0], call[1]); err == nil {
			t.Errorf("RemoveRepoDirIn(%q, %q) succeeded, want it refused", call[0], call[1])
		}
	}
	if !exists(kept) {
		t.Error("a refused call removed something")
	}
}

// The managed command is the same script behind sudo -u agentrunner; this runs it without sudo.
func TestRemoveRepoDirIn_ManagedScriptRemovesOnlyInsideTheFolder(t *testing.T) {
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	stubGitIdentity(t, "", "")
	dir, outsideFile := jobFolderWithLinksOut(t)
	run := func(dir, name string) error {
		cmd := newRepoCommand("sh", "-c", removeDirInScript, "sh", dir, name)
		return exec.Command("bash", "-c", cmd.Args[len(cmd.Args)-1]).Run()
	}

	if err := run(dir, "job_1"); err != nil {
		t.Fatalf("the managed script: %v", err)
	}
	if exists(filepath.Join(dir, "job_1")) || !exists(outsideFile) {
		t.Error("the managed script did not remove job_1, or removed a file outside the folder")
	}

	link := filepath.Join(resolvedTempDir(t), "root")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if err := run(link, "job_2"); err == nil || !exists(filepath.Join(dir, "job_2")) {
		t.Error("the managed script removed something in a folder reached through a link")
	}
}
