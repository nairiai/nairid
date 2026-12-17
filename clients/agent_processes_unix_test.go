//go:build !windows

package clients

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// forgetShutdownStop lets later tests start agent CLIs again.
func forgetShutdownStop(t *testing.T) {
	t.Helper()
	t.Setenv("AGENT_EXEC_USER", "")
	t.Cleanup(func() {
		agentProcesses.Lock()
		defer agentProcesses.Unlock()
		agentProcesses.stopping = false
	})
}

type streamedRun struct {
	output string
	err    error
}

// runScript runs script as an agent CLI in the background and returns once it printed its first line.
func runScript(t *testing.T, script string) (firstLine string, done <-chan streamedRun) {
	t.Helper()
	lines := make(chan string, 10)
	finished := make(chan streamedRun, 1)
	go func() {
		cmd := BuildAgentCommandWithContext(context.Background(), "sh", "-c", script)
		output, err := RunCommandStreaming(context.Background(), cmd, func(line []byte) { lines <- string(line) })
		finished <- streamedRun{output: output, err: err}
	}()
	select {
	case line := <-lines:
		return line, finished
	case run := <-finished:
		t.Fatalf("the script ended before printing: %+v", run)
	case <-time.After(10 * time.Second):
		t.Fatal("the script printed nothing")
	}
	return "", nil
}

func waitForRun(t *testing.T, done <-chan streamedRun) streamedRun {
	t.Helper()
	select {
	case run := <-done:
		return run
	case <-time.After(10 * time.Second):
		t.Fatal("the run did not end after the stop")
	}
	return streamedRun{}
}

func TestStopAgentProcesses_KillsAGroupThatIgnoresSIGTERM(t *testing.T) {
	forgetShutdownStop(t)
	// The ignored SIGTERM is inherited by the background child, as by a CLI's own tool processes.
	line, done := runScript(t, `trap '' TERM; sleep 60 & echo "child=$!"; wait`)
	child, err := strconv.Atoi(strings.TrimPrefix(line, "child="))
	if err != nil {
		t.Fatalf("read the child pid from %q: %v", line, err)
	}

	grace := 200 * time.Millisecond
	started := time.Now()
	terminated, killed := StopAgentProcesses(grace)
	if terminated != 1 || killed != 1 {
		t.Errorf("terminated %d and killed %d, want 1 and 1", terminated, killed)
	}
	if waited := time.Since(started); waited < grace {
		t.Errorf("killed after %s, before the %s grace", waited, grace)
	}

	run := waitForRun(t, done)
	var cmdErr *CommandError
	if !errors.Is(run.err, ErrStoppedForShutdown) || !errors.As(run.err, &cmdErr) {
		t.Fatalf("run ended with %v (%T), want a CommandError for a shutdown stop", run.err, run.err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(child, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("the CLI's child %d still runs after the stop", child)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Claude exits 0 on a signal it handles; the run must still not read as a finished turn.
func TestStopAgentProcesses_ACLIThatExitsCleanlyOnSIGTERMIsNotKilledButStillStopped(t *testing.T) {
	forgetShutdownStop(t)
	_, done := runScript(t, `trap 'exit 0' TERM; echo ready; while :; do sleep 0.05; done`)

	started := time.Now()
	terminated, killed := StopAgentProcesses(5 * time.Second)
	if terminated != 1 || killed != 0 {
		t.Errorf("terminated %d and killed %d, want 1 and 0", terminated, killed)
	}
	if waited := time.Since(started); waited > 3*time.Second {
		t.Errorf("waited %s for a CLI that ended on SIGTERM", waited)
	}
	if run := waitForRun(t, done); !errors.Is(run.err, ErrStoppedForShutdown) {
		t.Errorf("run ended with %v, want ErrStoppedForShutdown", run.err)
	}
}

func TestStopAgentProcesses_NoCLIStartsAfterIt(t *testing.T) {
	forgetShutdownStop(t)
	if terminated, killed := StopAgentProcesses(time.Second); terminated != 0 || killed != 0 {
		t.Errorf("terminated %d and killed %d with nothing running", terminated, killed)
	}

	marker := t.TempDir() + "/ran"
	script := "touch " + marker
	streamed := BuildAgentCommandWithContext(context.Background(), "sh", "-c", script)
	_, err := RunCommandStreaming(context.Background(), streamed, nil)
	if !errors.Is(err, ErrStoppedForShutdown) {
		t.Errorf("streamed run returned %v, want ErrStoppedForShutdown", err)
	}
	_, err = RunCommandCombined(BuildAgentCommandWithContext(context.Background(), "sh", "-c", script))
	if !errors.Is(err, ErrStoppedForShutdown) {
		t.Errorf("combined run returned %v, want ErrStoppedForShutdown", err)
	}
	if syscall.Access(marker, 0) == nil {
		t.Error("a CLI started after the shutdown stop ran")
	}
}

func TestRunCommandCombined_ReturnsBothStreams(t *testing.T) {
	forgetShutdownStop(t)
	cmd := BuildAgentCommandWithContext(context.Background(), "sh", "-c", "echo out; echo err >&2")
	out, err := RunCommandCombined(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(out); !strings.Contains(got, "out") || !strings.Contains(got, "err") {
		t.Errorf("got %q, want stdout and stderr", got)
	}
}
