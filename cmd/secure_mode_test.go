package main

import "testing"

// Secure mode is the mode in which the agent cannot push or open PRs by itself.
func TestSecureModeIsOnlyWhereTheAgentCannotPushByItself(t *testing.T) {
	cases := []struct {
		agent, permissionMode string
		secure                bool
	}{
		{"claude", "acceptEdits", true},
		{"codex", "acceptEdits", true},
		{"cursor", "acceptEdits", false},
		{"claude", "bypassPermissions", false},
		{"codex", "bypassPermissions", false},
		{"opencode", "bypassPermissions", false},
	}
	for _, c := range cases {
		if got := inSecureMode(c.agent, c.permissionMode); got != c.secure {
			t.Errorf("%s with %s: secure mode %v, want %v", c.agent, c.permissionMode, got, c.secure)
		}
	}
}
