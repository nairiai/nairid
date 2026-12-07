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

// A job laid out in a job folder gives the client both its folder and its outbound folder, on every turn.
func TestCodexService_TheJobFolderAndTheOutboundDirReachTheClientTogether(t *testing.T) {
	const jobFolder, dir = "/home/agentrunner/.eksec_jobs/backend-bot/j1", "/config/attachments/j1"
	for _, model := range []string{"gpt-5.5", ""} {
		t.Run("model "+model, func(t *testing.T) {
			var seen [][2]string
			record := func(options *clients.CodexOptions) (string, error) {
				if options == nil {
					seen = append(seen, [2]string{"nil options", ""})
				} else {
					seen = append(seen, [2]string{options.WorkDir, options.OutboundDir})
				}
				return "", errors.New("stop after the launch")
			}
			mock := &services.MockCodexClient{
				StartNewSessionFunc: func(_ string, options *clients.CodexOptions) (string, error) { return record(options) },
				ContinueSessionFunc: func(_, _ string, options *clients.CodexOptions) (string, error) { return record(options) },
			}
			service := NewCodexService(mock, t.TempDir(), model)

			_, _ = service.StartNewConversationWithProgress(context.Background(), "ship it", "", jobFolder, "", 0, dir, nil)
			_, _ = service.ContinueConversationWithProgress(context.Background(), "thread_1", "go on", "", jobFolder, "", 0, dir, nil)

			if want := [][2]string{{jobFolder, dir}, {jobFolder, dir}}; !slices.Equal(seen, want) {
				t.Errorf("the client got (folder, outbound folder) %q, want %q", seen, want)
			}
		})
	}
}
