package codex

import (
	"reflect"
	"slices"
	"testing"

	"nairid/clients"
)

func TestBuildBaseArgs_Effort(t *testing.T) {
	c := NewCodexClient("bypassPermissions", "")
	execArgs := []string{
		"-c", "features.apps=false", "-c", "features.plugins=false",
		"--search", "exec", "--dangerously-bypass-approvals-and-sandbox", "--json", "--skip-git-repo-check",
	}

	tests := []struct {
		name    string
		options *clients.CodexOptions
		want    []string
	}{
		{"nil options", nil, execArgs},
		{"empty effort gives today's args", &clients.CodexOptions{Model: "gpt-5.5"}, append([]string{"-m", "gpt-5.5"}, execArgs...)},
		{"effort is a global -c override before exec", &clients.CodexOptions{Model: "gpt-5.5", Effort: "xhigh"},
			append([]string{"-m", "gpt-5.5", "-c", "model_reasoning_effort=xhigh"}, execArgs...)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := c.buildBaseArgs(t.Context(), tt.options)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBuildBaseArgs_DisablesPersonalToolSourcesInEveryMode(t *testing.T) {
	want := []string{"-C", "/work", "-c", "features.apps=false", "-c", "features.plugins=false", "--search", "exec"}
	for _, mode := range []string{"bypassPermissions", "default"} {
		t.Run(mode, func(t *testing.T) {
			got := NewCodexClient(mode, "/work").buildBaseArgs(t.Context(), &clients.CodexOptions{Sandbox: "read-only"})
			if !reflect.DeepEqual(got[:len(want)], want) {
				t.Fatalf("got %v, want prefix %v", got, want)
			}
		})
	}
}

func TestOnlyManagedCodexRunsNoLoginShells(t *testing.T) {
	client := NewCodexClient("bypassPermissions", "")
	for user, want := range map[string]bool{"agentrunner": true, "": false} {
		t.Setenv("AGENT_EXEC_USER", user)
		for name, args := range map[string][]string{
			"exec": client.buildBaseArgs(t.Context(), nil), "app-server": client.buildServerArgs(t.Context(), nil),
		} {
			if got := slices.Contains(args, "allow_login_shell=false"); got != want {
				t.Errorf("%s as %q: allow_login_shell=false is %v, want %v", name, user, got, want)
			}
		}
	}
}
