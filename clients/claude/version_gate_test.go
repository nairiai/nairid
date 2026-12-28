package claude

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"nairid/clients"
)

// stubClaudeVersion makes the version probe print output, forgets any version read before, and counts the probes.
func stubClaudeVersion(t *testing.T, output string, err error) *int {
	t.Helper()
	probes := 0
	saved := runClaudeVersion
	runClaudeVersion = func(context.Context) (string, error) {
		probes++
		return output, err
	}
	outboundDirOnce = sync.Once{}
	settingsJSONOnce = sync.Once{}
	accountSwitchOnce = sync.Once{}
	t.Cleanup(func() {
		runClaudeVersion = saved
		outboundDirOnce = sync.Once{}
		settingsJSONOnce = sync.Once{}
		accountSwitchOnce = sync.Once{}
	})
	return &probes
}

// Claude Code gets the no-attribution settings only from 1.0.69, the first version that reads --settings as JSON.
// Below that, or with an unknown version, a new and a resumed session get the command they got before the settings.
func TestClaudeGetsTheNoAttributionSettingsOnlyFromVersion1069(t *testing.T) {
	versions := []struct {
		name          string
		versionAnswer string
		want          bool
	}{
		{"1.0.69", "echo '1.0.69 (Claude Code)'", true},
		{"2.0.61", "echo '2.0.61 (Claude Code)'", true},
		{"2.1.334", "echo '2.1.334 (Claude Code)'", true},
		{"1.0.68", "echo '1.0.68 (Claude Code)'", false},
		{"version check fails", "exit 1", false},
		{"no version in the answer", "echo 'Claude Code'", false},
	}
	modes := []struct {
		mode           string
		permissionArgs []string
	}{
		{"bypassPermissions", []string{"--dangerously-skip-permissions"}},
		{"acceptEdits", []string{"--permission-mode", "acceptEdits", "--allowedTools", "mcp__nairi"}},
	}
	withoutTheSettings := map[string][]string{
		"new session":     {"--verbose", "--output-format", "stream-json", "-p", testPrompt, "--model", "sonnet"},
		"resumed session": {"--verbose", "--output-format", "stream-json", "--resume", "session-1", "-p", testPrompt, "--model", "sonnet"},
	}
	for _, version := range versions {
		for _, mode := range modes {
			for _, start := range claudeStarts {
				t.Run(version.name+"/"+mode.mode+"/"+start.name, func(t *testing.T) {
					setRepoMode(t, true)
					argsFile := installRecordingClaudeAnswering(t, version.versionAnswer)
					client := NewClaudeClient(mode.mode, func() []string { return []string{"mcp__nairi"} })

					if err := start.run(client, &clients.ClaudeOptions{Model: "sonnet"}); err != nil {
						t.Fatal(err)
					}

					want := slices.Clone(mode.permissionArgs)
					if version.want {
						want = append(want, "--settings", noAttributionSettings)
					}
					want = append(want, withoutTheSettings[start.name]...)
					if got := recordedArgs(t, argsFile); !slices.Equal(got, want) {
						t.Errorf("claude got %q, want %q", got, want)
					}
				})
			}
		}
	}
}

func TestClaudeVersionForTheSettingsIsReadOnceAndOnlyWithARepo(t *testing.T) {
	installRecordingClaude(t)
	probes := stubClaudeVersion(t, "2.1.334 (Claude Code)\n", nil)
	// A resumed turn also reads the version for the account flag; that read is not under test.
	accountSwitchArgs(t.Context())
	*probes = 0
	client := NewClaudeClient("bypassPermissions", nil)
	startAll := func() {
		for _, start := range claudeStarts {
			if err := start.run(client, nil); err != nil {
				t.Fatal(err)
			}
		}
	}

	setRepoMode(t, false)
	startAll()
	if *probes != 0 {
		t.Fatalf("the version was read %d time(s) for an agent with no repository", *probes)
	}
	setRepoMode(t, true)
	startAll()
	startAll()
	if *probes != 1 {
		t.Errorf("the version was read %d times, want once", *probes)
	}
}

// Claude Code gets the job's outbound folder only from 1.0.18, the first version that knows --add-dir. Below that,
// or with an unknown version, the command is the one it got before.
func TestClaudeGetsTheOutboundDirOnlyFromVersion1018(t *testing.T) {
	const dir = "/config/attachments/job_1"
	allow := func() []string { return []string{"mcp__nairi"} }
	tests := []struct {
		output string
		err    error
		want   bool
	}{
		{"1.0.18 (Claude Code)\n", nil, true},
		{"2.1.334 (Claude Code)\n", nil, true},
		{"1.0.17 (Claude Code)\n", nil, false},
		{"", errors.New("executable file not found"), false},
		{"Claude Code\n", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.output, func(t *testing.T) {
			stubClaudeVersion(t, tt.output, tt.err)
			client := NewClaudeClient("acceptEdits", allow)
			without := client.buildPermissionArgs(t.Context(), &clients.ClaudeOptions{})
			with := client.buildPermissionArgs(t.Context(), &clients.ClaudeOptions{OutboundDir: dir})

			if got := slices.Contains(with, "--add-dir"); got != tt.want {
				t.Errorf("--add-dir passed = %t, want %t: %q", got, tt.want, with)
			}
			if !tt.want && !slices.Equal(with, without) {
				t.Errorf("the command changed:\n got %q\nwant %q", with, without)
			}
		})
	}
}

func TestClaudeVersionIsReadOnceAndOnlyWhenAFolderIsPassedOutsideBypass(t *testing.T) {
	probes := stubClaudeVersion(t, "2.1.334 (Claude Code)\n", nil)
	bypass := NewClaudeClient("bypassPermissions", nil)
	secure := NewClaudeClient("acceptEdits", nil)

	bypass.buildPermissionArgs(t.Context(), &clients.ClaudeOptions{OutboundDir: "/config/attachments/job_1"})
	secure.buildPermissionArgs(t.Context(), &clients.ClaudeOptions{})
	secure.buildPermissionArgs(t.Context(), nil)
	if *probes != 0 {
		t.Fatalf("the version was read %d time(s) without a folder to pass", *probes)
	}
	for range 3 {
		secure.buildPermissionArgs(t.Context(), &clients.ClaudeOptions{OutboundDir: "/config/attachments/job_1"})
	}
	if *probes != 1 {
		t.Errorf("the version was read %d times, want once", *probes)
	}
}

// A turn stopped during the first version check does not leave the version unknown: the next turn gets the folder.
func TestClaudeTurnStoppedDuringTheFirstVersionCheckLeavesTheNextTurnTheFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in claude is a shell script")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\nsleep 0.5\necho '1.0.18 (Claude Code)'\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AGENT_EXEC_USER", "")
	saved := runClaudeVersion
	runClaudeVersion = clients.CLIVersionProbe("claude")
	outboundDirOnce = sync.Once{}
	t.Cleanup(func() {
		runClaudeVersion = saved
		outboundDirOnce = sync.Once{}
	})

	client := NewClaudeClient("acceptEdits", nil)
	options := &clients.ClaudeOptions{OutboundDir: "/config/attachments/job_1"}
	stopped, stop := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer stop()
	client.buildPermissionArgs(stopped, options)
	if next := client.buildPermissionArgs(t.Context(), options); !slices.Contains(next, "--add-dir") {
		t.Errorf("the turn after a stopped first version check gets no folder: %q", next)
	}
}

// Only a resumed session may be told to go on under another login, and only if Claude Code knows the flag.
func TestClaudeResumesUnderAnotherAccountFromVersion21341(t *testing.T) {
	const flag = "--allow-account-switch"
	for version, want := range map[string]bool{
		"2.1.340 (Claude Code)\n": false,
		"2.1.341 (Claude Code)\n": true,
		"2.1.358 (Claude Code)\n": true,
		"unknown\n":               false,
	} {
		t.Run(version, func(t *testing.T) {
			stubClaudeVersion(t, version, nil)
			if got := slices.Contains(claudeArgv(t, "bypassPermissions", true, ""), flag); got != want {
				t.Errorf("resumed turn: %s passed = %v, want %v", flag, got, want)
			}
			if slices.Contains(claudeArgv(t, "bypassPermissions", false, ""), flag) {
				t.Errorf("new turn: %s passed", flag)
			}
		})
	}
}
