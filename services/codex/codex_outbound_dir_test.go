package codex

import (
	"context"
	"errors"
	"slices"
	"testing"

	"nairid/clients"
	"nairid/services"
)

// With a service model deriveCodexOptions copies the options field by field; without one, a folder
// alone must still give options.
func TestCodexService_OutboundDirReachesTheClientOnEveryTurn(t *testing.T) {
	const dir = "/config/attachments/job_1"
	for _, model := range []string{"gpt-5.5", ""} {
		t.Run("model "+model, func(t *testing.T) {
			var seen []string
			record := func(options *clients.CodexOptions) (string, error) {
				if options == nil {
					seen = append(seen, "nil options")
				} else {
					seen = append(seen, options.OutboundDir)
				}
				return "", errors.New("stop after the launch")
			}
			mock := &services.MockCodexClient{
				StartNewSessionFunc: func(_ string, options *clients.CodexOptions) (string, error) { return record(options) },
				ContinueSessionFunc: func(_, _ string, options *clients.CodexOptions) (string, error) { return record(options) },
			}
			service := NewCodexService(mock, t.TempDir(), model)

			_, _ = service.StartNewConversationWithProgress(context.Background(), "ship it", "", "", "", 0, dir, nil)
			_, _ = service.ContinueConversationWithProgress(context.Background(), "thread_1", "go on", "", "", "", 0, dir, nil)

			if want := []string{dir, dir}; !slices.Equal(seen, want) {
				t.Errorf("the client got folders %q, want %q", seen, want)
			}
		})
	}
}
