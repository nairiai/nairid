package claude

import (
	"slices"
	"testing"

	"nairid/clients"
)

func TestMemoryDirIsWritableOnlyOutsideBypass(t *testing.T) {
	stubClaudeVersion(t, "2.1.334 (Claude Code)\n", nil)
	clients.SetMemoryDir("/mem")
	t.Cleanup(func() { clients.SetMemoryDir("") })
	secure := NewClaudeClient("acceptEdits", nil)
	want := []string{"--permission-mode", "acceptEdits", "--add-dir", "/out", "--add-dir", "/mem"}
	if got := secure.buildPermissionArgs(t.Context(), &clients.ClaudeOptions{OutboundDir: "/out"}); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := secure.buildPermissionArgs(t.Context(), nil); !slices.Equal(got, slices.Delete(want, 2, 4)) {
		t.Errorf("without an outbound folder: %q", got)
	}
	bypass := NewClaudeClient("bypassPermissions", nil).buildPermissionArgs(t.Context(), nil)
	if !slices.Equal(bypass, []string{"--dangerously-skip-permissions"}) {
		t.Errorf("in bypass mode: %q", bypass)
	}
}
