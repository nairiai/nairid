package claude

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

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
