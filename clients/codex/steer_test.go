package codex

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"nairid/clients"
	"nairid/core"
)

// installFakeCodex puts a codex on PATH whose app server answers each request with the shell code in `on`, keyed
// by method. Requests and arguments go to the returned file.
func installFakeCodex(t *testing.T, version string, on map[string]string) (record string) {
	t.Helper()
	dir := t.TempDir()
	record = filepath.Join(dir, "record")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	steeringOnce, outboundDirOnce = sync.Once{}, sync.Once{}
	t.Cleanup(func() { steeringOnce, outboundDirOnce = sync.Once{}, sync.Once{} })
	answers := map[string]string{
		"initialize":    `say '{"id":1,"result":{}}'`,
		"thread/start":  `say '{"id":2,"result":{"thread":{"id":"th_1"}}}'`,
		"thread/resume": `usage tu_0 100 40 10; say '{"id":2,"result":{"thread":{"id":"th_1"}}}'`,
		"turn/start":    `say '{"id":3,"result":{}}' '{"method":"turn/started","params":{"threadId":"th_1","turn":{"id":"tu_1"}}}'; ` + finishTurn,
	}
	for method, code := range on {
		answers[method] = code
	}
	var cases strings.Builder
	for method, code := range answers {
		cases.WriteString("*'\"method\":\"" + method + "\"'*) " + code + " ;;\n")
	}
	script := `#!/bin/sh
if [ "$1" = --version ]; then echo 'codex-cli ` + version + `'; exit; fi
for a in "$@"; do printf 'arg %s\n' "$a"; done >> '` + record + `'
say() { printf '%s\n' "$@"; }
usage() { say '{"method":"thread/tokenUsage/updated","params":{"threadId":"th_1","turnId":"'$1'","tokenUsage":{"total":{"inputTokens":'$2',"cachedInputTokens":'$3',"outputTokens":'$4'}}}}'; }
answer() { say '{"method":"item/completed","params":{"threadId":"th_1","turnId":"tu_1","item":{"type":"agentMessage","id":"m","text":"'"$1"'"}}}'; }
completed() { say '{"method":"turn/completed","params":{"threadId":"'$1'","turn":{"id":"'$2'","status":"completed"}}}'; }
case " $* " in *" app-server "*) ;; *) say '{"type":"from.exec"}'; exit ;; esac
while read -r line; do
  printf '%s\n' "$line" >> '` + record + `'
  case "$line" in
` + cases.String() + `
  esac
done
`
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	return record
}

const finishTurn = `answer done; usage tu_1 300 120 30; completed th_1 tu_1`

func recorded(t *testing.T, file string) string {
	t.Helper()
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func steered(t *testing.T) (context.Context, *clients.Steering) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	steering := clients.NewSteering(ctx, nil)
	return clients.WithSteering(ctx, steering), steering
}

func TestCodexReadsMessagesWhileItWorks(t *testing.T) {
	record := installFakeCodex(t, "0.166.0", map[string]string{
		"turn/start": `say '{"method":"turn/started","params":{"threadId":"th_1","turn":{"id":"tu_1"}}}'; completed th_sub tu_sub`,
		"turn/steer": `say '{"method":"item/started","params":{"threadId":"th_1","turnId":"tu_1","item":{"type":"userMessage","id":"u","clientId":"cmsg_2"}}}'; ` + finishTurn,
	})
	ctx, steering := steered(t)
	delivered := make(chan error, 1)
	go func() {
		<-steering.Opened()
		delivered <- steering.Deliver("cmsg_2", "line one\nline \"two\"")
	}()
	var told []string
	out, err := NewCodexClient("bypassPermissions", t.TempDir()).StartNewSession(ctx, "the first prompt",
		&clients.CodexOptions{Model: "gpt-5.5", Effort: "high"}, func(line []byte) { told = append(told, string(line)) })
	if err != nil {
		t.Fatal(err)
	}
	if err := <-delivered; err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if want := strings.Join(told, "\n"); out != want {
		t.Errorf("output %q differs from the lines told %q", out, want)
	}
	for _, want := range []string{`"thread_id":"th_1"`, clients.CodexSteeredLine, `"text":"done"`, `"input_tokens":300`} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %s: %s", want, out)
		}
	}
	if !slices.Equal(steering.ConsumedIDs(), []string{"cmsg_2"}) {
		t.Errorf("read messages = %q", steering.ConsumedIDs())
	}
	if err := steering.Deliver("cmsg_3", "late"); err == nil {
		t.Error("a message was let in after the turn")
	}
	sent := recorded(t, record)
	for _, want := range []string{
		"arg model=gpt-5.5", "arg model_reasoning_effort=high", "arg sandbox_mode=danger-full-access", "arg approval_policy=never",
		"arg features.apps=false", `"expectedTurnId":"tu_1"`, `line one\nline \"two\"`,
	} {
		if !strings.Contains(sent, want) {
			t.Errorf("Codex was not given %s: %s", want, sent)
		}
	}
	if strings.Contains(sent, "arg the first prompt") {
		t.Error("the prompt is an argument, where other processes can read it")
	}
}

func TestAResumedCodexThreadCountsOnlyThisTurnsTokens(t *testing.T) {
	record := installFakeCodex(t, "0.166.0", nil)
	ctx, _ := steered(t)
	out, err := NewCodexClient("default", t.TempDir()).ContinueSession(ctx, "th_1", "again",
		&clients.CodexOptions{Sandbox: "read-only", OutboundDir: "/out"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := `"usage":{"cached_input_tokens":80,"input_tokens":200,"output_tokens":20}`; !strings.Contains(out, want) {
		t.Errorf("output lacks %s: %s", want, out)
	}
	sent := recorded(t, record)
	for _, want := range []string{`"threadId":"th_1"`, "arg sandbox_mode=read-only", `"sandbox":"read-only"`, `"approvalPolicy":"never"`, `arg sandbox_workspace_write.writable_roots=["/out"]`} {
		if !strings.Contains(sent, want) {
			t.Errorf("Codex was not given %s: %s", want, sent)
		}
	}
}

func TestCodexExecRunsWhatTheAppServerDoesNotTake(t *testing.T) {
	refused := map[string]string{"thread/start": `say '{"id":2,"error":{"code":-32600,"message":"no"}}'`}
	for name, tt := range map[string]struct {
		version string
		on      map[string]string
		steer   bool
	}{
		"old version":     {"0.165.0", nil, true},
		"queued turn":     {"0.166.0", nil, false},
		"refused thread":  {"0.166.0", refused, true},
		"refused prompt":  {"0.166.0", map[string]string{"turn/start": `say '{"id":3,"error":{"message":"no"}}'`}, true},
		"crash at launch": {"0.166.0", map[string]string{"initialize": "exit 3"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			installFakeCodex(t, tt.version, tt.on)
			ctx := context.Background()
			if tt.steer {
				ctx, _ = steered(t)
			}
			out, err := NewCodexClient("bypassPermissions", t.TempDir()).StartNewSession(ctx, "hi", nil, nil)
			if err != nil || out != `{"type":"from.exec"}` {
				t.Fatalf("got %q, %v", out, err)
			}
		})
	}
}

// Running the prompt again could repeat what the agent already did.
func TestAPromptCodexMayHaveActedOnIsNotRunAgain(t *testing.T) {
	started := `say '{"method":"turn/started","params":{"threadId":"th_1","turn":{"id":"tu_1"}}}'; `
	for name, tt := range map[string]struct{ code, want string }{
		"crash before an answer": {"exit 0", "ended before its turn"},
		"crash mid-turn":         {started + "echo boom >&2; exit 1", "boom"},
		"failed turn": {started + `say '{"method":"turn/completed","params":{"threadId":"th_1","turn":{"id":"tu_1","status":"failed","error":{"message":"limit reached"}}}}'`,
			"limit reached"},
	} {
		t.Run(name, func(t *testing.T) {
			installFakeCodex(t, "0.166.0", map[string]string{"turn/start": tt.code})
			ctx, _ := steered(t)
			_, err := NewCodexClient("bypassPermissions", t.TempDir()).StartNewSession(ctx, "hi", nil, nil)
			commandErr, ok := core.IsClaudeCommandErr(err)
			if !ok || !strings.Contains(commandErr.Output+err.Error(), tt.want) || strings.Contains(commandErr.Output, "from.exec") {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestCodexIsRefusedWhatNeedsAUser(t *testing.T) {
	record := installFakeCodex(t, "0.166.0", map[string]string{
		"turn/start": `say '{"method":"turn/started","params":{"threadId":"th_1","turn":{"id":"tu_1"}}}' '{"id":"q1","method":"item/tool/requestUserInput","params":{}}'; read -r l; echo "$l" >> "$(dirname "$0")/record"; ` + finishTurn,
	})
	ctx, _ := steered(t)
	if _, err := NewCodexClient("bypassPermissions", t.TempDir()).StartNewSession(ctx, "hi", nil, nil); err != nil {
		t.Fatal(err)
	}
	if sent := recorded(t, record); !strings.Contains(sent, `"id":"q1"`) || !strings.Contains(sent, "-32601") {
		t.Errorf("the question was not answered: %s", sent)
	}
}

func TestAServerThatStaysAfterItsTurnIsStopped(t *testing.T) {
	grace := serverExitGrace
	serverExitGrace = 100 * time.Millisecond
	t.Cleanup(func() { serverExitGrace = grace })
	installFakeCodex(t, "0.166.0", map[string]string{
		"turn/start": `say '{"method":"turn/started","params":{"threadId":"th_1","turn":{"id":"tu_1"}}}'; ` + finishTurn + `; exec sleep 60`,
	})
	ctx, _ := steered(t)
	out, err := NewCodexClient("bypassPermissions", t.TempDir()).StartNewSession(ctx, "hi", nil, nil)
	if err != nil || !strings.Contains(out, `"text":"done"`) {
		t.Fatalf("got %q, %v", out, err)
	}
}

func TestAStoppedCodexTurnKeepsItsThread(t *testing.T) {
	installFakeCodex(t, "0.166.0", map[string]string{
		"turn/start": `say '{"method":"turn/started","params":{"threadId":"th_1","turn":{"id":"tu_1"}}}'; exec sleep 60`,
	})
	ctx, steering := steered(t)
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		<-steering.Opened()
		cancel()
	}()
	_, err := NewCodexClient("bypassPermissions", t.TempDir()).StartNewSession(ctx, "hi", nil, nil)
	commandErr, ok := core.IsClaudeCommandErr(err)
	if !ok || !strings.Contains(commandErr.Output, `"thread_id":"th_1"`) || errors.Is(err, clients.ErrStoppedForShutdown) {
		t.Fatalf("got %v", err)
	}
}

// A thread that ran without a sandbox must not keep that once its agent has one.
func TestAResumedCodexThreadGetsTheCurrentSandbox(t *testing.T) {
	record := installFakeCodex(t, "0.166.0", nil)
	for mode, want := range map[string]string{"bypassPermissions": "danger-full-access", "default": "workspace-write"} {
		ctx, _ := steered(t)
		if _, err := NewCodexClient(mode, t.TempDir()).ContinueSession(ctx, "th_1", "again", nil, nil); err != nil {
			t.Fatal(err)
		}
		if sent := recorded(t, record); !strings.Contains(sent, `"sandbox":"`+want+`"`) {
			t.Errorf("%s: the thread was not resumed with %s: %s", mode, want, sent)
		}
	}
}

func TestADiagnosticInsideACodexMessageDoesNotHideIt(t *testing.T) {
	installFakeCodex(t, "0.166.0", map[string]string{
		"turn/start": `say '{"method":"turn/started","params":{"threadId":"th_1","turn":{"id":"tu_1"}}}'`,
		"turn/steer": `printf '%s' '{"method":"item/started","params":{"threadId":"th_1","turnId":"tu_1","item":{"type":"userMe'; ` +
			`printf 'warning: slow disk\n' >&2; say 'ssage","id":"u","clientId":"cmsg_2"}}}'; ` + finishTurn,
	})
	ctx, steering := steered(t)
	go func() {
		<-steering.Opened()
		_ = steering.Deliver("cmsg_2", "second")
	}()
	if _, err := NewCodexClient("bypassPermissions", t.TempDir()).StartNewSession(ctx, "hi", nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := steering.ConsumedIDs(); !slices.Equal(got, []string{"cmsg_2"}) {
		t.Errorf("read messages = %q, want cmsg_2", got)
	}
}

// Each case runs in a process of its own, because no agent CLI starts after a shutdown.
func TestAShutdownKeepsOnlyAFinishedCodexTurn(t *testing.T) {
	const caseEnv = "NAIRID_TEST_SHUTDOWN_AT"
	stopAt := os.Getenv(caseEnv)
	if stopAt == "" {
		for _, at := range []string{"turn.completed", "turn.started"} {
			t.Run(at, func(t *testing.T) {
				cmd := exec.Command(os.Args[0], "-test.run=^TestAShutdownKeepsOnlyAFinishedCodexTurn$", "-test.timeout=30s")
				cmd.Env = append(os.Environ(), caseEnv+"="+at)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
			})
		}
		return
	}
	code := `say '{"method":"turn/started","params":{"threadId":"th_1","turn":{"id":"tu_1"}}}'; `
	if stopAt == "turn.completed" {
		code += finishTurn + "; "
	}
	installFakeCodex(t, "0.166.0", map[string]string{"turn/start": code + "exec sleep 60"})
	ctx, _ := steered(t)
	stopped := make(chan struct{})
	out, err := NewCodexClient("bypassPermissions", t.TempDir()).StartNewSession(ctx, "hi", nil, func(line []byte) {
		if strings.Contains(string(line), `"type":"`+stopAt+`"`) {
			go func() {
				defer close(stopped)
				clients.StopAgentProcesses(5 * time.Second)
			}()
		}
	})
	<-stopped
	if stopAt == "turn.completed" {
		if err != nil || !strings.Contains(out, `"text":"done"`) {
			t.Fatalf("a finished answer was lost, so its prompt would run again: %q, %v", out, err)
		}
		return
	}
	if !errors.Is(err, clients.ErrStoppedForShutdown) {
		t.Fatalf("a cut turn must run again after the restart, got %v", err)
	}
}

func TestAnMCPToolCallKeepsItsArgumentsAndResult(t *testing.T) {
	var item serverItem
	if err := json.Unmarshal([]byte(`{"id":"i","type":"mcpToolCall","server":"github","tool":"create_pull_request","status":"completed",
		"arguments":{"title":"x"},"result":{"content":[]}}`), &item); err != nil {
		t.Fatal(err)
	}
	line, err := json.Marshal(item.asExecItem())
	if err != nil {
		t.Fatal(err)
	}
	if want := `"arguments":{"title":"x"}`; !strings.Contains(string(line), want) {
		t.Errorf("%s lacks %s", line, want)
	}
	if want := `"result":{"content":[]}`; !strings.Contains(string(line), want) {
		t.Errorf("%s lacks %s", line, want)
	}
}
