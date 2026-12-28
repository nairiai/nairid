package codex

import (
	"testing"
)

func TestExtractCodexResult_KeepsAnAnswerALateMessageFollowed(t *testing.T) {
	const (
		command = `{"type":"item.completed","item":{"type":"command_execution","command":"ls"}}` + "\n"
		steer   = `{"type":"nairid.steered"}` + "\n"
	)
	says := func(text string) string {
		return `{"type":"item.completed","item":{"type":"agent_message","text":"` + text + `"}}` + "\n"
	}
	for name, tt := range map[string]struct{ output, want string }{
		"no message":                {says("Looking") + command + says("Done"), "Done"},
		"joined mid-work":           {says("Looking") + command + steer + says("Done both"), "Done both"},
		"sent during the answer":    {says("First") + steer + command + says("Second"), "First\n\nSecond"},
		"two during the answer":     {says("First") + steer + steer + says("Second"), "First\n\nSecond"},
		"nothing said after it":     {says("First") + steer, "First"},
		"after each of two answers": {says("A") + steer + says("B") + steer + says("C"), "A\n\nB\n\nC"},
	} {
		t.Run(name, func(t *testing.T) {
			messages, err := MapCodexOutputToMessages(tt.output)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := ExtractCodexResult(messages); err != nil || got != tt.want {
				t.Fatalf("got %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}
