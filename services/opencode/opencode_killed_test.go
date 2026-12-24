package opencode

import (
	"context"
	"errors"
	"testing"
	"time"

	"nairid/clients"
	"nairid/core"
	"nairid/services"
)

func TestOpenCodeService_AKilledRunIsNotItsLastOutput(t *testing.T) {
	killed := &core.ErrClaudeCommandErr{
		Agent:  "OpenCode",
		Err:    &core.ErrAgentKilled{Agent: "OpenCode", Err: errors.New("signal: killed")},
		Output: `{"type":"text","timestamp":1759406015783,"sessionID":"ses_1","part":{"type":"text","text":"Running the tests now."}}`,
	}
	mock := &services.MockOpenCodeClient{
		StartNewSessionFunc: func(string, *clients.OpenCodeOptions) (string, error) { return "", killed },
		ContinueSessionFunc: func(string, string, *clients.OpenCodeOptions) (string, error) { return "", killed },
	}
	service := NewOpenCodeService(mock, t.TempDir(), "")

	_, startErr := service.StartNewConversationWithProgress(context.Background(), "ship it", "", "", "", time.Hour, "", nil)
	_, continueErr := service.ContinueConversationWithProgress(context.Background(), "ses_1", "go on", "", "", "", time.Hour, "", nil)

	for _, err := range []error{startErr, continueErr} {
		if _, ok := core.IsAgentKilled(err); !ok {
			t.Errorf("got %v, want the kill", err)
		}
	}
}
