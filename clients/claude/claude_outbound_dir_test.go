//go:build !windows

package claude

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

// claudeArgv runs one new or resumed session against a stand-in claude and returns its arguments.
func claudeArgv(t *testing.T, mode string, resume bool, outboundDir string) []string {
	t.Helper()
	argv := testsupport.InstallArgvRecordingCLI(t, "claude")
	client := NewClaudeClient(mode, func() []string { return []string{"mcp__nairi"} })
	options := &clients.ClaudeOptions{Model: "sonnet", Effort: "high", SystemPrompt: "be brief", OutboundDir: outboundDir}
	var err error
	if resume {
		_, err = client.ContinueSession(context.Background(), "sess_1", outboundTestPrompt, options, nil)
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

// todaysClaudeArgv is the command nairid ran before the outbound folder was passed.
func todaysClaudeArgv(permissionFlags []string, resume bool) []string {
	args := slices.Concat(permissionFlags, []string{"--verbose", "--output-format", "stream-json"})
	if resume {
		args = append(args, "--resume", "sess_1")
	}
	return append(args, "-p", outboundTestPrompt, "--model", "sonnet", "--effort", "high", "--append-system-prompt", "be brief")
}

func TestClaudeSecureModeOpensOnlyTheJobsOutboundDir(t *testing.T) {
	stubClaudeVersion(t, "2.1.334 (Claude Code)\n", nil)
	dir := filepath.Join(t.TempDir(), "attachments", "job_1")
	for _, resume := range []bool{false, true} {
		t.Run(turnName(resume), func(t *testing.T) {
			without := claudeArgv(t, "acceptEdits", resume, "")
			today := todaysClaudeArgv([]string{"--permission-mode", "acceptEdits", "--allowedTools", "mcp__nairi"}, resume)
			if !slices.Equal(without, today) {
				t.Fatalf("without a folder:\n got %q\nwant %q", without, today)
			}
			with := claudeArgv(t, "acceptEdits", resume, dir)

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
			if p := slices.Index(with, "-p"); p < 0 || with[p+1] != outboundTestPrompt {
				t.Errorf("the prompt does not directly follow -p in %q", with)
			}
			if slices.Contains(with, filepath.Dir(dir)) {
				t.Errorf("the folder above the job's own is named in %q", with)
			}
		})
	}
}

func TestClaudeBypassCommandIgnoresTheOutboundDir(t *testing.T) {
	probes := stubClaudeVersion(t, "2.1.334 (Claude Code)\n", nil)
	// A resumed turn also reads the version for the account flag; that read is not under test.
	accountSwitchArgs(t.Context())
	*probes = 0
	defer func() {
		if *probes != 0 {
			t.Errorf("bypass mode read the Claude Code version %d time(s)", *probes)
		}
	}()
	dir := filepath.Join(t.TempDir(), "attachments", "job_1")
	for _, resume := range []bool{false, true} {
		t.Run(turnName(resume), func(t *testing.T) {
			today := todaysClaudeArgv([]string{"--dangerously-skip-permissions"}, resume)
			for _, outboundDir := range []string{"", dir} {
				if got := claudeArgv(t, "bypassPermissions", resume, outboundDir); !slices.Equal(got, today) {
					t.Errorf("bypass command with folder %q:\n got %q\nwant %q", outboundDir, got, today)
				}
			}
		})
	}
}
