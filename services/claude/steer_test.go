package claude

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"nairid/core"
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

func TestOnlyAnsweredMessagesCountAsAnswered(t *testing.T) {
	failed := `{"type":"result","subtype":"success","is_error":true,"result":"API error","session_id":"s"}`
	output := strings.Join([]string{
		promptReplay, failed,
		steerReplay, steerReplay, says("m1", "answer"), ends("answer"),
		steerReplay, says("m2", "looking"),
	}, "\n")
	err := (&ClaudeService{}).handleClaudeClientError(
		&core.ErrClaudeCommandErr{Err: errors.New("exit status 1"), Output: output}, "failed")
	var partly *core.ErrPartlyAnswered
	if !errors.As(err, &partly) {
		t.Fatalf("got %#v", err)
	}
	answered, unanswered := partly.Split([]string{"a", "b", "c", "d"})
	if !slices.Equal(answered, []string{"b", "c"}) || !slices.Equal(unanswered, []string{"a", "d"}) {
		t.Errorf("answered %q, failed %q", answered, unanswered)
	}
}

// The run ended with an error after it had answered A and read B. A's answer is kept, but it is not B's.
func TestARunThatFailsOnALateMessage(t *testing.T) {
	answeredA := []string{initLine, promptReplay, says("m1", "answer A"), ends("answer A"), initLine, steerReplay}
	failed := `{"type":"result","subtype":"success","is_error":true,"result":"API error","session_id":"s"}`
	crash := func(output string) error {
		return &core.ErrClaudeCommandErr{Err: errors.New("exit status 1"), Output: output}
	}
	tests := []struct {
		name       string
		after      []string
		end        func(string) error
		answered   bool
		wantAnswer string
		wantErr    string
	}{
		{"it timed out before B's answer", []string{says("m2", "looking")}, killedAtDeadline, false, "answer A", "session timed out"},
		{"it crashed before B's answer", []string{says("m2", "looking")}, crash, false, "answer A", "exit status 1"},
		{"B failed", []string{failed}, crash, false, "answer A", "API error"},
		{"B was answered too", []string{says("m2", "answer B"), ends("answer B")}, crash, true, "answer A\n\nanswer B", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output := strings.Join(append(append([]string{}, answeredA...), tt.after...), "\n")
			err := (&ClaudeService{}).handleClaudeClientError(tt.end(output), "failed")
			success, answered := core.IsClaudeCLISuccessfulResponse(err)
			if answered != tt.answered {
				t.Fatalf("reported as answered = %t, want %t: %v", answered, tt.answered, err)
			}
			if answered {
				if success.Result != tt.wantAnswer {
					t.Errorf("answer = %q, want %q", success.Result, tt.wantAnswer)
				}
				return
			}
			var partly *core.ErrPartlyAnswered
			if !errors.As(err, &partly) || partly.Answer != tt.wantAnswer ||
				!slices.Equal(partly.Answered, []int{0}) || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("got %#v (%v), want the answer %q and the error %q", err, err, tt.wantAnswer, tt.wantErr)
			}
		})
	}
}
