package claude

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"nairid/clients"
	"nairid/core"
	"nairid/services"
)

// A CLI killed mid-stream has its last text recovered as the reply; one the shutdown stopped must not,
// or its turn would be answered and acked half done.
func TestClaudeService_ACLIStoppedForShutdownIsNoReply(t *testing.T) {
	cut := &core.ErrClaudeCommandErr{
		Agent: "Claude",
		Err:   fmt.Errorf("%w: signal: killed", clients.ErrStoppedForShutdown),
		Output: strings.Join([]string{
			`{"type":"system","subtype":"init","session_id":"session-1","tools":[]}`,
			`{"type":"assistant","message":{"id":"msg_01","type":"message","content":[{"type":"text","text":"Let me look at the tests first."}]},"session_id":"session-1"}`,
		}, "\n"),
	}
	mockClient := &services.MockClaudeClient{
		StartNewSessionFunc: func(string, *clients.ClaudeOptions) (string, error) { return "", cut },
		ContinueSessionFunc: func(string, string, *clients.ClaudeOptions) (string, error) { return "", cut },
	}
	service := NewClaudeService(mockClient, t.TempDir(), "", nil, nil)

	result, err := service.StartNewConversationWithOptions(context.Background(), "a task", nil, nil)
	if result != nil || !errors.Is(err, clients.ErrStoppedForShutdown) {
		t.Errorf("start returned %+v, %v; want no reply and the shutdown stop", result, err)
	}
	result, err = service.ContinueConversationWithOptions(context.Background(), "session-1", "a task", nil, nil)
	if result != nil || !errors.Is(err, clients.ErrStoppedForShutdown) {
		t.Errorf("continue returned %+v, %v; want no reply and the shutdown stop", result, err)
	}
}
