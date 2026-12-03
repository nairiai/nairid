package claude

import (
	"context"
	"errors"
	"slices"
	"testing"

	"nairid/clients"
	"nairid/services"
)

func TestClaudeService_OutboundDirReachesTheClientOnEveryTurn(t *testing.T) {
	const dir = "/config/attachments/job_1"
	var seen []string
	record := func(options *clients.ClaudeOptions) (string, error) {
		seen = append(seen, options.OutboundDir)
		return "", errors.New("stop after the launch")
	}
	mock := &services.MockClaudeClient{
		StartNewSessionFunc: func(_ string, options *clients.ClaudeOptions) (string, error) { return record(options) },
		ContinueSessionFunc: func(_, _ string, options *clients.ClaudeOptions) (string, error) { return record(options) },
	}
	service := NewClaudeService(mock, t.TempDir(), "sonnet", nil, nil)

	_, _ = service.StartNewConversationWithProgress(context.Background(), "ship it", "", "", "", 0, dir, nil)
	_, _ = service.ContinueConversationWithProgress(context.Background(), "sess_1", "go on", "", "", "", 0, dir, nil)

	if want := []string{dir, dir}; !slices.Equal(seen, want) {
		t.Errorf("the client got folders %q, want %q", seen, want)
	}
}
