//go:build !windows

package codex

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"nairid/clients"
	"nairid/internal/testsupport"
)

// In secure mode a job laid out in a job folder starts Codex in the job folder, and the only other folder named
// is the job's own outbound folder, once, as for a job in one repo.
func TestCodexSecureModeInAJobFolderStartsThereAndAddsOnlyTheOutboundDir(t *testing.T) {
	stubCodexVersion(t, "codex-cli 0.159.3\n", nil)
	homeClone := t.TempDir()
	jobFolder := filepath.Join(t.TempDir(), ".eksec_jobs", "backend-bot", "j1")
	if err := os.MkdirAll(jobFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	outbound := filepath.Join(t.TempDir(), "attachments", "j1")
	run := func(t *testing.T, resume bool, outboundDir string) []string {
		t.Helper()
		argv := testsupport.InstallArgvRecordingCLI(t, "codex")
		client := NewCodexClient("acceptEdits", homeClone)
		options := &clients.CodexOptions{WorkDir: jobFolder, OutboundDir: outboundDir}
		var err error
		if resume {
			_, err = client.ContinueSession(context.Background(), "thread_1", outboundTestPrompt, options, nil)
		} else {
			_, err = client.StartNewSession(context.Background(), outboundTestPrompt, options, nil)
		}
		if err != nil {
			t.Fatal(err)
		}
		return argv()
	}
	for _, resume := range []bool{false, true} {
		t.Run(turnName(resume), func(t *testing.T) {
			without := run(t, resume, "")
			with := run(t, resume, outbound)

			if len(with) < 2 || with[0] != "-C" || with[1] != jobFolder {
				t.Fatalf("Codex does not start in the job folder: %q", with)
			}
			at := slices.Index(with, "--add-dir")
			if at < 0 || with[at+1] != outbound || slices.Index(with[at+1:], "--add-dir") >= 0 {
				t.Fatalf("want exactly one --add-dir %s in %q", outbound, with)
			}
			if rest := slices.Delete(slices.Clone(with), at, at+2); !slices.Equal(rest, without) {
				t.Errorf("the command changed besides one --add-dir:\n got %q\nwant %q", rest, without)
			}
			if sandbox := slices.Index(with, "--sandbox"); sandbox < 0 || with[sandbox+1] != "workspace-write" {
				t.Errorf("secure mode lost its sandbox: %q", with)
			}
			for _, closed := range []string{homeClone, filepath.Dir(outbound), filepath.Dir(jobFolder)} {
				if slices.Contains(with, closed) {
					t.Errorf("%s is named in %q", closed, with)
				}
			}
		})
	}
}
