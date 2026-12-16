package clients

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"time"
)

// ErrStoppedForShutdown ends an agent CLI run that nairid stopped because it is shutting down. The turn is
// cut short, so its output is never an answer.
var ErrStoppedForShutdown = errors.New("agent CLI stopped because nairid is shutting down")

type agentProcess struct {
	process *os.Process
	stopped bool // signalled by StopAgentProcesses
}

// agentProcesses are the agent CLIs running now. Once stopping is set no new one starts, so a turn still
// preparing cannot leave a CLI running after nairid exits.
var agentProcesses = struct {
	sync.Mutex
	running  map[*agentProcess]struct{}
	stopping bool
}{running: map[*agentProcess]struct{}{}}

// agentStopPoll is how often StopAgentProcesses looks whether the CLIs it terminated have ended.
var agentStopPoll = 20 * time.Millisecond

// startAgentProcess starts cmd and tracks it until finish, which takes the result of cmd.Wait.
func startAgentProcess(cmd *exec.Cmd) (finish func(waitErr error) error, err error) {
	agentProcesses.Lock()
	defer agentProcesses.Unlock()
	if agentProcesses.stopping {
		return nil, ErrStoppedForShutdown
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	tracked := &agentProcess{process: cmd.Process}
	agentProcesses.running[tracked] = struct{}{}
	return func(waitErr error) error {
		agentProcesses.Lock()
		defer agentProcesses.Unlock()
		delete(agentProcesses.running, tracked)
		if !tracked.stopped {
			return waitErr
		}
		// Claude exits 0 on a signal it handles, so a clean exit is still a cut turn.
		if waitErr == nil {
			return ErrStoppedForShutdown
		}
		return fmt.Errorf("%w: %w", ErrStoppedForShutdown, waitErr)
	}, nil
}

// StopAgentProcesses stops every running agent CLI for a shutdown: SIGTERM to each process group, then
// SIGKILL to those still running after grace. Their runs end with ErrStoppedForShutdown, and so does
// any CLI a turn tries to start afterwards.
func StopAgentProcesses(grace time.Duration) (terminated, killed int) {
	agentProcesses.Lock()
	agentProcesses.stopping = true
	targets := make([]*agentProcess, 0, len(agentProcesses.running))
	for tracked := range agentProcesses.running {
		tracked.stopped = true
		targets = append(targets, tracked)
	}
	agentProcesses.Unlock()

	for _, tracked := range targets {
		_ = terminateProcessTree(tracked.process)
	}
	deadline := time.Now().Add(grace)
	for stillRunning(targets) > 0 && time.Now().Before(deadline) {
		time.Sleep(agentStopPoll)
	}

	agentProcesses.Lock()
	defer agentProcesses.Unlock()
	for _, tracked := range targets {
		if _, running := agentProcesses.running[tracked]; running {
			_ = killProcessTree(tracked.process)
			killed++
		}
	}
	return len(targets), killed
}

// stillRunning counts the targets whose run has not returned from Wait.
func stillRunning(targets []*agentProcess) int {
	agentProcesses.Lock()
	defer agentProcesses.Unlock()
	count := 0
	for _, tracked := range targets {
		if _, running := agentProcesses.running[tracked]; running {
			count++
		}
	}
	return count
}

// RunCommandCombined is cmd.CombinedOutput for an agent CLI, which a shutdown can stop.
func RunCommandCombined(cmd *exec.Cmd) ([]byte, error) {
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	finish, err := startAgentProcess(cmd)
	if err != nil {
		return nil, err
	}
	err = finish(cmd.Wait())
	return output.Bytes(), err
}
