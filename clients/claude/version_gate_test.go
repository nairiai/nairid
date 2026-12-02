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
	t.Cleanup(func() {
		runClaudeVersion = saved
		outboundDirOnce = sync.Once{}
	})
	return &probes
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
		{"2.1.334\n", nil, false},
		{"Update available: 2.1.334\n1.0.17 (Claude Code)\n", nil, false},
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
