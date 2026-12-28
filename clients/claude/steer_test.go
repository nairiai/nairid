package claude

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"nairid/clients"
)

// installTalkingClaude puts a claude on PATH that repeats each message it reads, as Claude Code does, and gives a
// result after the first `answerAfter` messages. It exits when its stdin closes.
func installTalkingClaude(t *testing.T, version, answerAfter string) (argsFile string) {
	t.Helper()
	argsFile = installRecordingClaudeAnswering(t, "echo '"+version+" (Claude Code)'")
	steeringOnce = sync.Once{}
	t.Cleanup(func() { steeringOnce = sync.Once{} })
	script := `#!/bin/sh
if [ "$1" = --version ]; then echo '` + version + ` (Claude Code)'; exit; fi
for a in "$@"; do printf '%s\n' "$a"; done > "$CLAUDE_ARGS_FILE"
case " $* " in *" --input-format "*) ;; *) exit ;; esac
n=0
while read -r line; do
  n=$((n+1))
  printf '%s\n' "$line" | sed 's/^{/{"isReplay":true,/'
  if [ $n = ` + answerAfter + ` ]; then echo '{"type":"result","result":"ok"}'; fi
done
`
	if err := os.WriteFile(filepath.Join(filepath.Dir(argsFile), "claude"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	return argsFile
}

func TestClaudeReadsMessagesWhileItWorks(t *testing.T) {
	argsFile := installTalkingClaude(t, "2.1.308", "2")
	var told []string
	steering := clients.NewSteering(context.Background(), func(id string) { told = append(told, id) })
	delivered := make(chan error, 1)
	go func() {
		<-steering.Opened()
		delivered <- steering.Deliver("cmsg_2", "line one\nline \"two\"")
	}()

	client := NewClaudeClient("bypassPermissions", nil)
	out, err := client.StartNewSession(clients.WithSteering(context.Background(), steering), "the first prompt",
		&clients.ClaudeOptions{Model: "sonnet"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-delivered; err != nil {
		t.Fatalf("deliver: %v", err)
	}
	args := recordedArgs(t, argsFile)
	for _, want := range []string{"-p", "--input-format", "--replay-user-messages"} {
		if !slices.Contains(args, want) {
			t.Errorf("args %q lack %s", args, want)
		}
	}
	if slices.Contains(args, "the first prompt") {
		t.Error("the prompt is an argument too, so Claude Code would run it twice")
	}
	first, second := strings.Index(out, "the first prompt"), strings.Index(out, `line one\nline \"two\"`)
	if first < 0 || second < first {
		t.Errorf("Claude Code did not read the prompt and then the message: %s", out)
	}
	if want := []string{"cmsg_2"}; !slices.Equal(steering.ConsumedIDs(), want) || !slices.Equal(told, want) {
		t.Errorf("read messages = %q, told %q, want %q", steering.ConsumedIDs(), told, want)
	}
	if err := steering.Deliver("cmsg_3", "late"); err == nil {
		t.Error("a message was let in after the result")
	}
}

// Claude Code that never reads must not hang nairid's reading of its output, nor the end of the run.
func TestAMessageClaudeNeverReadIsNotPartOfTheTurn(t *testing.T) {
	installTalkingClaude(t, "2.1.308", "1")
	steering := clients.NewSteering(context.Background(), nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-steering.Opened()
		<-steering.Context().Done()
		if err := steering.Deliver("cmsg_2", strings.Repeat("x", 1<<20)); err == nil {
			t.Error("delivered to a finished run")
		}
	}()
	client := NewClaudeClient("bypassPermissions", nil)
	if _, err := client.ContinueSession(clients.WithSteering(context.Background(), steering), "s1", "prompt", nil, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the delivery hangs")
	}
	if got := steering.ConsumedIDs(); len(got) != 0 {
		t.Errorf("read messages = %q, want none", got)
	}
}

func TestClaudeGetsItsPromptAsBeforeWhenMessagesWait(t *testing.T) {
	offered := func() context.Context {
		return clients.WithSteering(context.Background(), clients.NewSteering(context.Background(), nil))
	}
	tests := []struct {
		name, version string
		ctx           context.Context
	}{
		{"an older Claude Code", "2.1.307", offered()},
		{"the agent queues messages", "2.1.308", context.Background()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			argsFile := installTalkingClaude(t, tt.version, "1")
			if _, err := NewClaudeClient("bypassPermissions", nil).StartNewSession(tt.ctx, "the prompt", nil, nil); err != nil {
				t.Fatal(err)
			}
			args := recordedArgs(t, argsFile)
			if slices.Contains(args, "--input-format") || !slices.Contains(args, "the prompt") {
				t.Errorf("args = %q", args)
			}
			if steering := clients.SteeringFrom(tt.ctx); steering != nil && steering.Deliver("m", "x") == nil {
				t.Error("a message was let in")
			}
		})
	}
}

// What Claude Code writes to stderr comes without a newline, right before a line nairid must read.
func TestADiagnosticDoesNotHideWhatClaudeSaid(t *testing.T) {
	argsFile := installTalkingClaude(t, "2.1.308", "2")
	path := filepath.Join(filepath.Dir(argsFile), "claude")
	script, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	noisy := strings.Replace(string(script), "  n=$((n+1))\n", "  n=$((n+1))\n  printf 'warning: slow disk' >&2\n", 1)
	noisy = strings.Replace(noisy, "then echo '{\"type\":\"result\"", "then printf 'warning: nearly done' >&2; echo '{\"type\":\"result\"", 1)
	if strings.Count(noisy, "warning") != 2 {
		t.Fatal("the stub has no diagnostics")
	}
	if err := os.WriteFile(path, []byte(noisy), 0755); err != nil {
		t.Fatal(err)
	}
	steering := clients.NewSteering(context.Background(), nil)
	go func() {
		<-steering.Opened()
		_ = steering.Deliver("cmsg_2", "second")
	}()
	out, err := NewClaudeClient("bypassPermissions", nil).StartNewSession(clients.WithSteering(context.Background(), steering),
		"first", &clients.ClaudeOptions{SessionTimeout: 20 * time.Second}, nil)
	if err != nil {
		t.Fatalf("Claude Code was left waiting: %v", err)
	}
	if got := steering.ConsumedIDs(); !slices.Equal(got, []string{"cmsg_2"}) {
		t.Errorf("read messages = %q, want cmsg_2", got)
	}
	if !strings.Contains(out, "warning: nearly done") {
		t.Error("the diagnostics are lost")
	}
}
