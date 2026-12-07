package claude

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"nairid/clients"
)

// installRecordingClaude puts a claude first on PATH that answers --version as a current Claude Code and writes each
// argument of any other start on its own line.
func installRecordingClaude(t *testing.T) (argsFile string) {
	t.Helper()
	return installRecordingClaudeAnswering(t, "echo '2.1.334 (Claude Code)'")
}

// installRecordingClaudeAnswering is installRecordingClaude whose answer to --version is the shell command
// versionAnswer. The version read for the settings before is forgotten.
func installRecordingClaudeAnswering(t *testing.T, versionAnswer string) (argsFile string) {
	t.Helper()
	settingsJSONOnce = sync.Once{}
	t.Cleanup(func() { settingsJSONOnce = sync.Once{} })
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args")
	script := "#!/bin/sh\nif [ \"$1\" = --version ]; then " + versionAnswer + "; exit; fi\n" +
		"for a in \"$@\"; do printf '%s\\n' \"$a\"; done > \"$CLAUDE_ARGS_FILE\"\n"
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CLAUDE_ARGS_FILE", argsFile)
	t.Setenv("AGENT_EXEC_USER", "")
	return argsFile
}

// installFakeSudo runs the hosted command as this user: it drops "-u <user>" and runs the rest.
func installFakeSudo(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n[ \"$1\" = -u ] || exit 97\nshift 2\nexec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
}

func setRepoMode(t *testing.T, on bool) {
	t.Helper()
	original := clients.IsRepoMode()
	clients.SetRepoMode(on)
	t.Cleanup(func() { clients.SetRepoMode(original) })
}

func recordedArgs(t *testing.T, argsFile string) []string {
	t.Helper()
	data, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("claude was not started: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func settingsValues(args []string) []string {
	var values []string
	for i, arg := range args {
		if arg == "--settings" && i+1 < len(args) {
			values = append(values, args[i+1])
		}
	}
	return values
}

const testPrompt = "fix the login bug in acme/api"

var claudeStarts = []struct {
	name string
	run  func(c *ClaudeClient, options *clients.ClaudeOptions) error
}{
	{"new session", func(c *ClaudeClient, options *clients.ClaudeOptions) error {
		_, err := c.StartNewSession(context.Background(), testPrompt, options, nil)
		return err
	}},
	{"resumed session", func(c *ClaudeClient, options *clients.ClaudeOptions) error {
		_, err := c.ContinueSession(context.Background(), "session-1", testPrompt, options, nil)
		return err
	}},
}

func TestNoAttributionSettings_HidesClaudeCodesCommitAndPRLines(t *testing.T) {
	trimmed := strings.TrimSpace(noAttributionSettings)
	if !strings.HasPrefix(trimmed, "{") || !strings.HasSuffix(trimmed, "}") {
		t.Fatalf("Claude Code reads a --settings value as JSON only when it starts with { and ends with }, else as a file path: %s", noAttributionSettings)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(noAttributionSettings), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"includeCoAuthoredBy": false,
		"attribution":         map[string]any{"commit": "", "pr": ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestEveryClaudeStartWithARepoPassesTheNoAttributionSettings(t *testing.T) {
	allOptions := &clients.ClaudeOptions{Model: "sonnet", Effort: "high", SystemPrompt: "be brief", DisallowedTools: []string{"WebFetch"}}
	optionSets := []struct {
		name    string
		options *clients.ClaudeOptions
	}{
		{"nil options", nil},
		{"all options", allOptions},
		{"work dir", &clients.ClaudeOptions{WorkDir: os.TempDir()}},
	}
	for _, mode := range []string{"bypassPermissions", "acceptEdits"} {
		for _, opts := range optionSets {
			for _, start := range claudeStarts {
				t.Run(mode+"/"+opts.name+"/"+start.name, func(t *testing.T) {
					setRepoMode(t, true)
					argsFile := installRecordingClaude(t)
					client := NewClaudeClient(mode, func() []string { return []string{"mcp__nairi"} })

					if err := start.run(client, opts.options); err != nil {
						t.Fatal(err)
					}

					got := settingsValues(recordedArgs(t, argsFile))
					if !reflect.DeepEqual(got, []string{noAttributionSettings}) {
						t.Errorf("--settings values %q, want exactly one %q", got, noAttributionSettings)
					}
				})
			}
		}
	}
}

func TestHostedStartWithARepoHandsTheSettingsToClaudeUnchanged(t *testing.T) {
	for _, start := range claudeStarts {
		t.Run(start.name, func(t *testing.T) {
			setRepoMode(t, true)
			argsFile := installRecordingClaude(t)
			installFakeSudo(t)

			if err := start.run(NewClaudeClient("bypassPermissions", nil), nil); err != nil {
				t.Fatal(err)
			}

			got := settingsValues(recordedArgs(t, argsFile))
			if !reflect.DeepEqual(got, []string{noAttributionSettings}) {
				t.Errorf("--settings values %q, want exactly one %q", got, noAttributionSettings)
			}
		})
	}
}

func TestNoRepoAgentStartsClaudeWithTodaysArguments(t *testing.T) {
	agents := []struct {
		name           string
		mode           string
		hosted         bool
		permissionArgs []string
	}{
		{"self-hosted secure", "acceptEdits", false, []string{"--permission-mode", "acceptEdits"}},
		{"self-hosted bypass", "bypassPermissions", false, []string{"--dangerously-skip-permissions"}},
		{"hosted", "bypassPermissions", true, []string{"--dangerously-skip-permissions"}},
	}
	todaysArgs := map[string][]string{
		"new session":     {"--verbose", "--output-format", "stream-json", "-p", testPrompt, "--model", "sonnet"},
		"resumed session": {"--verbose", "--output-format", "stream-json", "--resume", "session-1", "-p", testPrompt, "--model", "sonnet"},
	}
	for _, agent := range agents {
		for _, start := range claudeStarts {
			t.Run(agent.name+"/"+start.name, func(t *testing.T) {
				setRepoMode(t, false)
				argsFile := installRecordingClaude(t)
				if agent.hosted {
					installFakeSudo(t)
				}

				if err := start.run(NewClaudeClient(agent.mode, nil), &clients.ClaudeOptions{Model: "sonnet"}); err != nil {
					t.Fatal(err)
				}

				want := append(append([]string{}, agent.permissionArgs...), todaysArgs[start.name]...)
				if got := recordedArgs(t, argsFile); !reflect.DeepEqual(got, want) {
					t.Errorf("claude got %q, want today's %q", got, want)
				}
			})
		}
	}
}

func TestClaudeStartsLeaveTheCustomersSettingsFilesAsTheyWere(t *testing.T) {
	setRepoMode(t, true)
	installRecordingClaude(t)
	home, repo := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	customerFiles := map[string]string{
		filepath.Join(home, ".claude", "settings.json"):       `{"attribution":{"commit":"Reviewed by Ana"},"permissions":{"allow":["Bash(make test)"]}}`,
		filepath.Join(repo, ".claude", "settings.json"):       `{"model":"sonnet"}`,
		filepath.Join(repo, ".claude", "settings.local.json"): `{"env":{"ACME_STAGE":"dev"}}`,
	}
	for path, content := range customerFiles {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	client := NewClaudeClient("acceptEdits", nil)
	options := &clients.ClaudeOptions{WorkDir: repo}

	if _, err := client.StartNewSession(context.Background(), "add a test", options, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ContinueSession(context.Background(), "session-1", "and run it", options, nil); err != nil {
		t.Fatal(err)
	}

	got := filesUnder(t, home, repo)
	if !reflect.DeepEqual(got, customerFiles) {
		t.Errorf("files after the starts: %v, want only the customer's own, unchanged: %v", got, customerFiles)
	}
}

func filesUnder(t *testing.T, roots ...string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			content, err := os.ReadFile(path)
			files[path] = string(content)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return files
}

func TestAppendOptionArgs(t *testing.T) {
	base := []string{"-p"}
	tests := []struct {
		name    string
		options *clients.ClaudeOptions
		want    []string
	}{
		{"nil options adds nothing", nil, []string{"-p"}},
		{"model only", &clients.ClaudeOptions{Model: "claude-opus-4-8"}, []string{"-p", "--model", "claude-opus-4-8"}},
		{"empty effort omits the flag", &clients.ClaudeOptions{Model: "claude-opus-4-8", Effort: ""}, []string{"-p", "--model", "claude-opus-4-8"}},
		{"effort follows model", &clients.ClaudeOptions{Model: "claude-opus-4-8", Effort: "max"}, []string{"-p", "--model", "claude-opus-4-8", "--effort", "max"}},
		{"all options", &clients.ClaudeOptions{Model: "sonnet", Effort: "low", SystemPrompt: "be brief", DisallowedTools: []string{"WebFetch", "Task"}},
			[]string{"-p", "--model", "sonnet", "--effort", "low", "--append-system-prompt", "be brief", "--disallowedTools", "WebFetch Task"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := appendOptionArgs(append([]string{}, base...), tt.options)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBuildPermissionArgs(t *testing.T) {
	allow := func() []string { return []string{"mcp__github", "mcp__nairi"} }
	none := func() []string { return nil }
	tests := []struct {
		name         string
		mode         string
		allowedTools func() []string
		want         []string
	}{
		{"bypass ignores allow rules", "bypassPermissions", allow, []string{"--dangerously-skip-permissions"}},
		{"acceptEdits allows the MCP servers", "acceptEdits", allow,
			[]string{"--permission-mode", "acceptEdits", "--allowedTools", "mcp__github mcp__nairi"}},
		{"no servers omits the flag", "acceptEdits", none, []string{"--permission-mode", "acceptEdits"}},
		{"nil provider omits the flag", "acceptEdits", nil, []string{"--permission-mode", "acceptEdits"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NewClaudeClient(tt.mode, tt.allowedTools).buildPermissionArgs(t.Context(), nil)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBuildPermissionArgs_OutboundDirIsWritableOnlyOutsideBypass(t *testing.T) {
	stubClaudeVersion(t, "2.1.334 (Claude Code)\n", nil)
	const dir = "/home/u/.config/eksecd/attachments/job_1"
	allow := func() []string { return []string{"mcp__github", "mcp__nairi"} }
	tests := []struct {
		name         string
		mode         string
		allowedTools func() []string
		options      *clients.ClaudeOptions
		want         []string
	}{
		{"acceptEdits adds the folder before the allow rules", "acceptEdits", allow, &clients.ClaudeOptions{OutboundDir: dir},
			[]string{"--permission-mode", "acceptEdits", "--add-dir", dir, "--allowedTools", "mcp__github mcp__nairi"}},
		{"acceptEdits without allow rules", "acceptEdits", nil, &clients.ClaudeOptions{OutboundDir: dir},
			[]string{"--permission-mode", "acceptEdits", "--add-dir", dir}},
		{"an empty folder adds nothing", "acceptEdits", allow, &clients.ClaudeOptions{},
			[]string{"--permission-mode", "acceptEdits", "--allowedTools", "mcp__github mcp__nairi"}},
		{"bypass adds nothing", "bypassPermissions", allow, &clients.ClaudeOptions{OutboundDir: dir},
			[]string{"--dangerously-skip-permissions"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NewClaudeClient(tt.mode, tt.allowedTools).buildPermissionArgs(t.Context(), tt.options)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}
