package clients

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"nairid/internal/testsupport"
)

func testSlackMCP() *SlackMCP {
	return &SlackMCP{
		Name: "nairi-slack", URL: "https://api.test/api/agents/mcp/slack", Authorization: "Bearer key-1",
		Headers: map[string]string{"X-AGENT-ID": "agent", "X-Nairi-Job-ID": "j_1", "X-Nairi-Turn-ID": "cmsg_1"},
	}
}

func TestSlackMCPIsNotInACommandWithoutIt(t *testing.T) {
	ctx := context.Background()
	if args := slices.Concat(ClaudeSlackMCPArgs(ctx), ClaudeSlackMCPAllowRule(ctx), CodexSlackMCPArgs(ctx)); len(args) != 0 {
		t.Errorf("args = %q", args)
	}
	before := []string{"A=1", openCodeConfigVariable + `={"theme":"x"}`}
	if env := withSlackMCP(ctx, "opencode", slices.Clone(before)); !slices.Equal(env, before) {
		t.Errorf("env = %q", env)
	}
}

func TestSlackMCPKeyIsOnlyInTheEnvironment(t *testing.T) {
	ctx := WithSlackMCP(context.Background(), testSlackMCP())
	args := strings.Join(slices.Concat(ClaudeSlackMCPArgs(ctx), CodexSlackMCPArgs(ctx)), " ")
	if strings.Contains(args, "key-1") {
		t.Errorf("the key is in the arguments: %s", args)
	}
	for _, want := range []string{
		`"X-Nairi-Job-ID":"j_1"`, `"Authorization":"${NAIRI_SLACK_MCP_KEY}"`,
		`mcp_servers.nairi-slack.http_headers={"X-AGENT-ID"="agent","X-Nairi-Job-ID"="j_1","X-Nairi-Turn-ID"="cmsg_1"}`,
		`mcp_servers.nairi-slack.env_http_headers={"Authorization"="NAIRI_SLACK_MCP_KEY"}`,
	} {
		if !strings.Contains(args, want) {
			t.Errorf("arguments lack %s:\n%s", want, args)
		}
	}
	for _, name := range []string{"claude", "codex", "opencode"} {
		if env := withSlackMCP(ctx, name, nil); !slices.Contains(env, "NAIRI_SLACK_MCP_KEY=Bearer key-1") {
			t.Errorf("%s does not get the key", name)
		}
	}
}

func TestSlackMCPJoinsTheOpenCodeConfigOfTheEnvironment(t *testing.T) {
	ctx := WithSlackMCP(context.Background(), testSlackMCP())
	env := withSlackMCP(ctx, "opencode", []string{openCodeConfigVariable + `={"theme":"x","mcp":{"own":{"type":"local"}}}`})
	var values []string
	for _, entry := range env {
		if value, found := strings.CutPrefix(entry, openCodeConfigVariable+"="); found {
			values = append(values, value)
		}
	}
	if len(values) != 1 || strings.Contains(values[0], "key-1") {
		t.Fatalf("config = %q", values)
	}
	var config struct {
		Theme string                    `json:"theme"`
		MCP   map[string]map[string]any `json:"mcp"`
	}
	if err := json.Unmarshal([]byte(values[0]), &config); err != nil {
		t.Fatal(err)
	}
	if config.Theme != "x" || config.MCP["own"] == nil || config.MCP["nairi-slack"]["url"] != testSlackMCP().URL {
		t.Errorf("config = %s", values[0])
	}
}

func TestManagedAgentGetsTheSlackKeyByFile(t *testing.T) {
	user := testsupport.InstallFakeAgentUser(t)
	t.Setenv("AGENT_EXEC_USER", "agent")
	ctx := WithSlackMCP(context.Background(), testSlackMCP())
	cmd := BuildAgentCommandWithContext(ctx, "sh", "-c", `printf '%s|%s' "$`+SlackMCPAuthVariable+`" "$1"`, "sh", "it's fine")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if want := testSlackMCP().Authorization + "|it's fine"; string(out) != want {
		t.Errorf("the agent got %q, want %q", out, want)
	}
	if calls := user.SudoCalls(); strings.Contains(calls, "key-1") {
		t.Errorf("the key is on a command line: %s", calls)
	}
}
