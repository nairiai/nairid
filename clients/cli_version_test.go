package clients

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"
	"time"
)

func TestCLIVersionAtLeast(t *testing.T) {
	codex := [3]int{0, 149, 0}
	claude := [3]int{1, 0, 18}
	tests := []struct {
		output string
		err    error
		line   *regexp.Regexp
		least  [3]int
		want   bool
	}{
		{"codex-cli 0.149.0\n", nil, CodexVersionLine, codex, true},
		{"codex-cli 0.159.3\n", nil, CodexVersionLine, codex, true},
		{"codex-cli 1.0.0\n", nil, CodexVersionLine, codex, true},
		{"codex-cli 0.148.9\n", nil, CodexVersionLine, codex, false},
		{"codex-cli 0.59.0\n", nil, CodexVersionLine, codex, false},
		{"codex-cli 0.149.0-alpha.2\n", nil, CodexVersionLine, codex, false},
		{"codex-cli 0.150.0-alpha.1\n", nil, CodexVersionLine, codex, true},
		{"2.1.334 (Claude Code)\n", nil, ClaudeCodeVersionLine, claude, true},
		{"1.0.18 (Claude Code)\n", nil, ClaudeCodeVersionLine, claude, true},
		{"1.0.17 (Claude Code)\n", nil, ClaudeCodeVersionLine, claude, false},
		{"", nil, CodexVersionLine, codex, false},
		{"codex-cli dev\n", nil, CodexVersionLine, codex, false},
		{"codex-cli 99999999999999999999.0.0\n", nil, CodexVersionLine, codex, false},
		{"codex-cli 0.159.3\n", errors.New("exit status 1"), CodexVersionLine, codex, false},
		{"0.159.3\n", nil, CodexVersionLine, codex, false},
		{"Note: codex-cli 0.159.3 is available\ncodex-cli 0.148.0\n", nil, CodexVersionLine, codex, false},
		{"Note: Node.js 18.19.0 is not supported\ncodex-cli 0.149.0\n", nil, CodexVersionLine, codex, true},
		{"2.1.334\n", nil, ClaudeCodeVersionLine, claude, false},
		{"Update available: 2.1.334\n1.0.17 (Claude Code)\n", nil, ClaudeCodeVersionLine, claude, false},
		{"codex-cli 0.159.3\n", nil, ClaudeCodeVersionLine, claude, false},
	}
	for _, tt := range tests {
		probe := func(context.Context) (string, error) { return tt.output, tt.err }
		if got := CLIVersionAtLeast(t.Context(), "tool", probe, tt.line, tt.least); got != tt.want {
			t.Errorf("%q (err %v) at least %v = %t, want %t", tt.output, tt.err, tt.least, got, tt.want)
		}
	}
}

// installFakeCLI puts an executable called name first on PATH that runs script.
func installFakeCLI(t *testing.T, name, script string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake CLI is a shell script")
	}
	t.Setenv("AGENT_EXEC_USER", "")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// Only what the tool prints on stdout is read, so a warning on stderr that holds a version number does not decide.
func TestCLIVersionProbe_ReadsTheVersionFromStdoutOnly(t *testing.T) {
	tests := []struct {
		name, stderr, stdout string
		line                 *regexp.Regexp
		least                [3]int
		want                 bool
	}{
		{"codex", "codex-cli 0.159.3 is available", "codex-cli 0.148.0", CodexVersionLine, [3]int{0, 149, 0}, false},
		{"codex", "codex-cli 0.148.0 settings were found", "codex-cli 0.149.0", CodexVersionLine, [3]int{0, 149, 0}, true},
		{"claude", "2.1.334 (Claude Code) is available", "1.0.17 (Claude Code)", ClaudeCodeVersionLine, [3]int{1, 0, 18}, false},
		{"claude", "1.0.17 (Claude Code) settings were found", "1.0.18 (Claude Code)", ClaudeCodeVersionLine, [3]int{1, 0, 18}, true},
	}
	for _, tt := range tests {
		t.Run(tt.stderr, func(t *testing.T) {
			installFakeCLI(t, tt.name, "echo '"+tt.stderr+"' >&2\necho '"+tt.stdout+"'")
			if got := CLIVersionAtLeast(t.Context(), tt.name, CLIVersionProbe(tt.name), tt.line, tt.least); got != tt.want {
				t.Errorf("stdout %q, stderr %q at least %v = %t, want %t", tt.stdout, tt.stderr, tt.least, got, tt.want)
			}
		})
	}
}

// A turn stopped before or during the check does not cut it short, so the tool's real version is still read.
func TestCLIVersionProbe_AStoppedTurnStillReadsTheVersion(t *testing.T) {
	installFakeCLI(t, "codex", "sleep 0.5\necho 'codex-cli 0.149.0'")
	stoppedBefore, stop := context.WithCancel(t.Context())
	stop()
	stoppedDuring, stopLater := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer stopLater()

	for name, ctx := range map[string]context.Context{"before": stoppedBefore, "during": stoppedDuring} {
		if !CLIVersionAtLeast(ctx, "Codex", CLIVersionProbe("codex"), CodexVersionLine, [3]int{0, 149, 0}) {
			t.Errorf("a turn stopped %s the check did not read codex-cli 0.149.0", name)
		}
	}
}

// A tool that does not answer is stopped by the check's own timeout.
func TestCLIVersionProbe_EndsAfterItsOwnTimeout(t *testing.T) {
	installFakeCLI(t, "codex", "exec sleep 60")
	saved := cliVersionTimeout
	cliVersionTimeout = 200 * time.Millisecond
	t.Cleanup(func() { cliVersionTimeout = saved })

	start := time.Now()
	if CLIVersionAtLeast(t.Context(), "Codex", CLIVersionProbe("codex"), CodexVersionLine, [3]int{0, 149, 0}) {
		t.Error("a tool that never answered counts as new enough")
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("the check took %s with a timeout of %s", took, cliVersionTimeout)
	}
}
