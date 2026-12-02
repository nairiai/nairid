package codex

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"nairid/clients"
)

// stubCodexVersion makes the version probe print output, forgets any version read before, and counts the probes.
func stubCodexVersion(t *testing.T, output string, err error) *int {
	t.Helper()
	probes := 0
	saved := runCodexVersion
	runCodexVersion = func(context.Context) (string, error) {
		probes++
		return output, err
	}
	outboundDirOnce = sync.Once{}
	t.Cleanup(func() {
		runCodexVersion = saved
		outboundDirOnce = sync.Once{}
	})
	return &probes
}

// Codex gets the job's outbound folder only from 0.149.0. Below that, or with an unknown version, the command is
// the one it got before.
func TestCodexGetsTheOutboundDirOnlyFromVersion0149(t *testing.T) {
	const dir = "/config/attachments/job_1"
	tests := []struct {
		output string
		err    error
		want   bool
	}{
		{"codex-cli 0.149.0\n", nil, true},
		{"codex-cli 0.159.3\n", nil, true},
		{"codex-cli 0.148.0\n", nil, false},
		{"codex-cli 0.70.0\n", nil, false},
		{"codex-cli 0.149.0-alpha.2\n", nil, false},
		{"", errors.New("executable file not found"), false},
		{"codex-cli dev\n", nil, false},
		{"0.150.0\n", nil, false},
		{"Note: codex-cli 0.150.0 is available\ncodex-cli 0.148.0\n", nil, false},
		{"Note: Node.js 18.19.0 is not supported\ncodex-cli 0.149.0\n", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.output, func(t *testing.T) {
			stubCodexVersion(t, tt.output, tt.err)
			client := NewCodexClient("acceptEdits", "/work")
			without := client.buildBaseArgs(t.Context(), &clients.CodexOptions{Model: "gpt-5.5"})
			with := client.buildBaseArgs(t.Context(), &clients.CodexOptions{Model: "gpt-5.5", OutboundDir: dir})

			if got := slices.Contains(with, "--add-dir"); got != tt.want {
				t.Errorf("--add-dir passed = %t, want %t: %q", got, tt.want, with)
			}
			if !tt.want && !slices.Equal(with, without) {
				t.Errorf("the command changed:\n got %q\nwant %q", with, without)
			}
		})
	}
}

func TestCodexVersionIsReadOnceAndOnlyWhenAFolderIsPassedOutsideBypass(t *testing.T) {
	probes := stubCodexVersion(t, "codex-cli 0.159.3\n", nil)
	bypass := NewCodexClient("bypassPermissions", "/work")
	secure := NewCodexClient("acceptEdits", "/work")

	bypass.buildBaseArgs(t.Context(), &clients.CodexOptions{OutboundDir: "/config/attachments/job_1"})
	secure.buildBaseArgs(t.Context(), &clients.CodexOptions{})
	secure.buildBaseArgs(t.Context(), nil)
	if *probes != 0 {
		t.Fatalf("the version was read %d time(s) without a folder to pass", *probes)
	}
	for range 3 {
		secure.buildBaseArgs(t.Context(), &clients.CodexOptions{OutboundDir: "/config/attachments/job_1"})
	}
	if *probes != 1 {
		t.Errorf("the version was read %d times, want once", *probes)
	}
}
