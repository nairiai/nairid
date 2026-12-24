// Package agentcmd holds what the agent CLI clients (Claude, Codex, OpenCode) share.
package agentcmd

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
	"time"

	"nairid/clients"
	"nairid/core"
	"nairid/core/log"
)

// WrapError converts a clients.CommandError to a core.ErrClaudeCommandErr,
// including timeout detection via context deadline.
func WrapError(ctx context.Context, err error, agentName string, timeout time.Duration) error {
	var cmdErr *clients.CommandError
	if errors.As(err, &cmdErr) {
		if ctx.Err() == context.DeadlineExceeded {
			log.Error("⏰ %s session timed out after %s", agentName, timeout)
			return &core.ErrClaudeCommandErr{
				Agent:  agentName,
				Err:    &core.ErrSessionTimeout{Timeout: timeout, Err: cmdErr.Err},
				Output: cmdErr.Output,
			}
		}
		if killedFromOutside(ctx, cmdErr.Err) {
			log.Error("💀 %s was killed, and not by nairid", agentName)
			return &core.ErrClaudeCommandErr{
				Agent:  agentName,
				Err:    &core.ErrAgentKilled{Agent: agentName, Err: cmdErr.Err},
				Output: cmdErr.Output,
			}
		}
		return &core.ErrClaudeCommandErr{
			Agent:  agentName,
			Err:    cmdErr.Err,
			Output: cmdErr.Output,
		}
	}
	return err
}

// killedFromOutside reports a SIGKILL that nairid did not send. nairid's own kills come from a done context
// or a shutdown. The kernel sends one when memory runs out.
func killedFromOutside(ctx context.Context, err error) bool {
	if ctx.Err() != nil || errors.Is(err, clients.ErrStoppedForShutdown) {
		return false
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGKILL
}
