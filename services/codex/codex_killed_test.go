package codex

import (
	"context"
	"errors"
	"testing"
	"time"

	"nairid/clients"
	"nairid/core"
	"nairid/services"
)

func TestCodexService_AKilledRunIsNotItsLastOutput(t *testing.T) {
	killed := &core.ErrClaudeCommandErr{
		Agent: "Codex",
		Err:   &core.ErrAgentKilled{Agent: "Codex", Err: errors.New("signal: killed")},
		Output: `{"type":"thread.started","thread_id":"thread_1"}
{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"Running the tests now."}}`,
	}
	mock := &services.MockCodexClient{
		StartNewSessionFunc: func(string, *clients.CodexOptions) (string, error) { return "", killed },
		ContinueSessionFunc: func(string, string, *clients.CodexOptions) (string, error) { return "", killed },
	}
	service := NewCodexService(mock, t.TempDir(), "gpt-5.5")

	_, startErr := service.StartNewConversationWithProgress(context.Background(), "ship it", "", "", "", time.Hour, "", nil)
	_, continueErr := service.ContinueConversationWithProgress(context.Background(), "thread_1", "go on", "", "", "", time.Hour, "", nil)

	for _, err := range []error{startErr, continueErr} {
		if _, ok := core.IsAgentKilled(err); !ok {
			t.Errorf("got %v, want the kill", err)
		}
	}
}
