package claude

import (
	"slices"
	"testing"

	"nairid/services"
)

func TestAToolCallIsReadFromItsUseAndItsResult(t *testing.T) {
	reader := newToolCallReader()
	lines := []string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"ok"},{"type":"tool_use","id":"a","name":"Bash","input":{"command":"gh pr create"}},{"type":"tool_use","id":"b","name":"mcp__github__create_pull_request","input":{"title":"x"}}]}}`,
		`{"type":"user","parent_tool_use_id":"sub","message":{"content":[{"type":"tool_result","tool_use_id":"b","is_error":true,"content":[{"type":"text","text":"no"}]}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a","content":"done"}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a","content":"again"}]}}`,
		`{"type":"user","message":{"content":"a \"tool_result\" in a text"}}`,
	}
	var got []services.ToolCall
	for _, line := range lines {
		got = append(got, reader.finishedIn([]byte(line))...)
	}
	want := []services.ToolCall{
		{Name: "mcp__github__create_pull_request", Input: `{"title":"x"}`, Output: `[{"type":"text","text":"no"}]`, Failed: true},
		{Name: "Bash", Input: "gh pr create", Output: `"done"`},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
