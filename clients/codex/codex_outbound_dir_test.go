//go:build !windows

package codex

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nairid/clients"
	"nairid/internal/testsupport"
)

const outboundTestPrompt = "write the report to a file"

// codexArgv runs one new or resumed session against a stand-in codex and returns its arguments.
func codexArgv(t *testing.T, mode, workDir string, resume bool, outboundDir string) []string {
	t.Helper()
	argv := testsupport.InstallArgvRecordingCLI(t, "codex")
	client := NewCodexClient(mode, workDir)
	options := &clients.CodexOptions{Model: "gpt-5.5", Effort: "high", OutboundDir: outboundDir}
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

func turnName(resume bool) string {
	if resume {
		return "resumed turn"
	}
	return "new turn"
}

// todaysCodexArgv is the command nairid ran before the outbound folder was passed.
func todaysCodexArgv(workDir string, permissionFlags []string, resume bool) []string {
	args := slices.Concat([]string{"-C", workDir, "-m", "gpt-5.5", "-c", "model_reasoning_effort=high",
		"-c", "features.apps=false", "-c", "features.plugins=false", "--search", "exec"},
		permissionFlags, []string{"--json", "--skip-git-repo-check"})
	if resume {
		return append(args, "resume", "thread_1", outboundTestPrompt)
	}
	return append(args, outboundTestPrompt)
}

func TestCodexSecureModeOpensOnlyTheJobsOutboundDir(t *testing.T) {
	stubCodexVersion(t, "codex-cli 0.159.3\n", nil)
	dir := filepath.Join(t.TempDir(), "attachments", "job_1")
	workDir := t.TempDir()
	for _, resume := range []bool{false, true} {
		t.Run(turnName(resume), func(t *testing.T) {
			without := codexArgv(t, "acceptEdits", workDir, resume, "")
			if today := todaysCodexArgv(workDir, []string{"--sandbox", "workspace-write"}, resume); !slices.Equal(without, today) {
				t.Fatalf("without a folder:\n got %q\nwant %q", without, today)
			}
			with := codexArgv(t, "acceptEdits", workDir, resume, dir)

			at := slices.Index(with, "--add-dir")
			if at < 0 || at+2 >= len(with) || with[at+1] != dir {
				t.Fatalf("no --add-dir %s in %q", dir, with)
			}
			if rest := slices.Delete(slices.Clone(with), at, at+2); !slices.Equal(rest, without) {
				t.Errorf("the command changed besides one --add-dir:\n got %q\nwant %q", rest, without)
			}
			if next := with[at+2]; !strings.HasPrefix(next, "--") {
				t.Errorf("--add-dir %s is followed by %q, not by another flag", dir, next)
			}
			if sandbox := slices.Index(with, "--sandbox"); sandbox < slices.Index(with, "exec") || sandbox > at {
				t.Errorf("--add-dir is not an exec option next to --sandbox in %q", with)
			}
			if resume && at > slices.Index(with, "resume") {
				t.Errorf("--add-dir comes after resume in %q", with)
			}
			if with[len(with)-1] != outboundTestPrompt {
				t.Errorf("the prompt is not last in %q", with)
			}
			if slices.Contains(with, filepath.Dir(dir)) {
				t.Errorf("the folder above the job's own is named in %q", with)
			}
		})
	}
}

func TestCodexBypassCommandIgnoresTheOutboundDir(t *testing.T) {
	probes := stubCodexVersion(t, "codex-cli 0.159.3\n", nil)
	defer func() {
		if *probes != 0 {
			t.Errorf("bypass mode read the Codex version %d time(s)", *probes)
		}
	}()
	dir := filepath.Join(t.TempDir(), "attachments", "job_1")
	workDir := t.TempDir()
	for _, resume := range []bool{false, true} {
		t.Run(turnName(resume), func(t *testing.T) {
			today := todaysCodexArgv(workDir, []string{"--dangerously-bypass-approvals-and-sandbox"}, resume)
			for _, outboundDir := range []string{"", dir} {
				if got := codexArgv(t, "bypassPermissions", workDir, resume, outboundDir); !slices.Equal(got, today) {
					t.Errorf("bypass command with folder %q:\n got %q\nwant %q", outboundDir, got, today)
				}
			}
		})
	}
}
