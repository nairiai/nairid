package clients

import (
	"errors"
	"testing"
)

func TestCLIVersionAtLeast(t *testing.T) {
	codex := [3]int{0, 149, 0}
	tests := []struct {
		output string
		err    error
		least  [3]int
		want   bool
	}{
		{"codex-cli 0.149.0\n", nil, codex, true},
		{"codex-cli 0.159.3\n", nil, codex, true},
		{"codex-cli 1.0.0\n", nil, codex, true},
		{"codex-cli 0.148.9\n", nil, codex, false},
		{"codex-cli 0.59.0\n", nil, codex, false},
		{"codex-cli 0.149.0-alpha.2\n", nil, codex, false},
		{"codex-cli 0.150.0-alpha.1\n", nil, codex, true},
		{"2.1.334 (Claude Code)\n", nil, [3]int{1, 0, 18}, true},
		{"1.0.18 (Claude Code)\n", nil, [3]int{1, 0, 18}, true},
		{"1.0.17 (Claude Code)\n", nil, [3]int{1, 0, 18}, false},
		{"", nil, codex, false},
		{"codex-cli dev\n", nil, codex, false},
		{"codex-cli 99999999999999999999.0.0\n", nil, codex, false},
		{"codex-cli 0.159.3\n", errors.New("exit status 1"), codex, false},
	}
	for _, tt := range tests {
		probe := func() (string, error) { return tt.output, tt.err }
		if got := CLIVersionAtLeast("tool", probe, tt.least); got != tt.want {
			t.Errorf("%q (err %v) at least %v = %t, want %t", tt.output, tt.err, tt.least, got, tt.want)
		}
	}
}
