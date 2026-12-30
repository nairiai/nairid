package opencode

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
		{`{"type":"tool_use","part":{"tool":"bash","state":{"status":"completed","input":{"command":"gh pr create"},"output":"out","metadata":{"exit":0}}}}`,
			[]services.ToolCall{{Name: "bash", Input: "gh pr create", Output: "out"}}},
		{`{"type":"tool_use","part":{"tool":"bash","state":{"status":"completed","input":{"command":"gh pr create"},"output":"out","metadata":{"exit":1}}}}`,
			[]services.ToolCall{{Name: "bash", Input: "gh pr create", Output: "out", Failed: true}}},
		{`{"type":"tool_use","part":{"tool":"github_create_pull_request","state":{"status":"completed","input":{"title":"x"},"output":"out","metadata":{}}}}`,
			[]services.ToolCall{{Name: "github_create_pull_request", Input: `{"title":"x"}`, Output: "out"}}},
		{`{"type":"tool_use","part":{"tool":"bash","state":{"status":"running","input":{"command":"gh pr create"}}}}`, nil},
		{`{"type":"text","part":{"text":"a \"tool_use\" in a text"}}`, nil},
	}
	for _, c := range cases {
		if got := finishedToolCallsIn([]byte(c.line)); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", c.line, got, c.want)
		}
	}
}
