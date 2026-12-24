//go:build !windows

package agentcmd

import (
	"context"
	"fmt"
	"os/exec"
	"testing"
	"time"

	"nairid/clients"
	"nairid/core"
)

func TestWrapError_AKillNairidDidNotSend(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancelExpired := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancelExpired()
	<-expired.Done()

	killed := exec.Command("sh", "-c", "kill -KILL $$").Run()
	terminated := exec.Command("sh", "-c", "kill -TERM $$").Run()
	failed := exec.Command("sh", "-c", "exit 1").Run()

	tests := []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"SIGKILL", context.Background(), killed, true},
		{"SIGTERM", context.Background(), terminated, false},
		{"plain failure", context.Background(), failed, false},
		{"SIGKILL after the user stopped the turn", canceled, killed, false},
		{"SIGKILL at the session timeout", expired, killed, false},
		{"SIGKILL in a shutdown", context.Background(), fmt.Errorf("%w: %w", clients.ErrStoppedForShutdown, killed), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := WrapError(tt.ctx, &clients.CommandError{Err: tt.err, Output: "partial"}, "OpenCode", time.Hour)

			if _, got := core.IsAgentKilled(err); got != tt.want {
				t.Errorf("killed from outside = %t, want %t: %v", got, tt.want, err)
			}
			if cmdErr, ok := core.IsClaudeCommandErr(err); !ok || cmdErr.Output != "partial" {
				t.Errorf("the CLI output was not kept: %v", err)
			}
		})
	}
}
