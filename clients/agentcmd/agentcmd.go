// Package agentcmd holds what the agent CLI clients (Claude, Codex, OpenCode) share.
package agentcmd

import (
	"context"
	"errors"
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
		return &core.ErrClaudeCommandErr{
			Agent:  agentName,
			Err:    cmdErr.Err,
			Output: cmdErr.Output,
		}
	}
	return err
}
