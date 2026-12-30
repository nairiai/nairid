package codex

import (
	"slices"
	"testing"

	"nairid/services"
)

func TestFinishedToolCallsIn(t *testing.T) {
	cases := []struct {
		line string
		want []services.ToolCall
	}{
		{`{"type":"item.completed","item":{"type":"command_execution","command":"gh pr create","aggregated_output":"out","exit_code":0,"status":"completed"}}`,
			[]services.ToolCall{{Name: "command_execution", Input: "gh pr create", Output: "out"}}},
		{`{"type":"item.completed","item":{"type":"command_execution","command":"gh pr create","aggregated_output":"out","exit_code":1,"status":"failed"}}`,
			[]services.ToolCall{{Name: "command_execution", Input: "gh pr create", Output: "out", Failed: true}}},
		{`{"type":"item.completed","item":{"type":"mcp_tool_call","server":"github","tool":"create_pull_request","arguments":{"title":"x"},"result":{"content":[]},"status":"completed"}}`,
			[]services.ToolCall{{Name: "create_pull_request", Input: `{"title":"x"}`, Output: `{"content":[]}`}}},
		{`{"type":"item.started","item":{"type":"command_execution","command":"gh pr create"}}`, nil},
		{`{"type":"item.completed","item":{"type":"agent_message","text":"done"}}`, nil},
	}
	for _, c := range cases {
		if got := finishedToolCallsIn([]byte(c.line)); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", c.line, got, c.want)
		}
	}
}
