package claude

import (
	"strings"
	"testing"

	"nairid/services"
)

func steeredRun(t *testing.T, lines ...string) []services.ClaudeMessage {
	t.Helper()
	messages, err := services.MapClaudeOutputToMessages(strings.Join(lines, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return messages
}

const (
	promptReplay = `{"type":"user","uuid":"u1","isReplay":true,"session_id":"s","message":{"role":"user","content":"first"}}`
	steerReplay  = `{"type":"user","uuid":"u2","isReplay":true,"session_id":"s","message":{"role":"user","content":"second"}}`
	toolUse      = `{"type":"assistant","session_id":"s","message":{"id":"m0","type":"message","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}]}}`
	toolResult   = `{"type":"user","session_id":"s","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"hi"}]}}`
	initLine     = `{"type":"system","subtype":"init","session_id":"s"}`
)

func says(id, text string) string {
	return `{"type":"assistant","session_id":"s","message":{"id":"` + id + `","type":"message","content":[{"type":"text","text":"` + text + `"}]}}`
}

func ends(text string) string {
	return `{"type":"result","subtype":"success","is_error":false,"result":"` + text + `","session_id":"s"}`
}

func TestExtractClaudeResult_WithMessagesThatJoinedTheTurn(t *testing.T) {
	tests := []struct {
		name  string
		lines []string
		want  string
	}{
		{"read before the answer: one answer", []string{
			initLine, promptReplay, toolUse, toolResult, steerReplay, says("m1", "both done"), ends("both done"),
		}, "both done"},
		{"read after the answer: both answers", []string{
			initLine, promptReplay, says("m1", "first answer"), ends("first answer"),
			initLine, steerReplay, says("m2", "second answer"), ends("second answer"),
		}, "first answer\n\nsecond answer"},
		{"a second result without a message: the last one, as before", []string{
			initLine, promptReplay, says("m1", "waiting"), ends("waiting"),
			initLine, says("m2", "finished"), ends("finished"),
		}, "finished"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := (&ClaudeService{}).extractClaudeResult(steeredRun(t, tt.lines...))
			if err != nil || got != tt.want {
				t.Errorf("answer = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}
