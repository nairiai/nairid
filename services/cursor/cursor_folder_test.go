package cursor

import (
	"context"
	"errors"
	"testing"

	"nairid/clients"
)

type folderRecordingCursorClient struct {
	folders []string
}

func (c *folderRecordingCursorClient) record(options *clients.CursorOptions) (string, error) {
	folder := ""
	if options != nil {
		folder = options.WorkDir
	}
	c.folders = append(c.folders, folder)
	return "", errors.New("stop here")
}

func (c *folderRecordingCursorClient) StartNewSession(_ context.Context, _ string, options *clients.CursorOptions) (string, error) {
	return c.record(options)
}

func (c *folderRecordingCursorClient) ContinueSession(_ context.Context, _, _ string, options *clients.CursorOptions) (string, error) {
	return c.record(options)
}

func TestCursorServiceGivesTheClientTheJobsFolder(t *testing.T) {
	const jobFolder = "/srv/acme-api"
	calls := map[string]func(*CursorService, string){
		"a turn that starts": func(s *CursorService, folder string) {
			_, _ = s.StartNewConversationWithProgress(context.Background(), "fix the login test", "be brief", folder, "", 0, nil)
		},
		"a turn that resumes": func(s *CursorService, folder string) {
			_, _ = s.ContinueConversationWithProgress(context.Background(), "session-1", "and the signup test", "", folder, "", 0, nil)
		},
		"nairid's own question to the session": func(s *CursorService, folder string) {
			_, _ = s.ContinueConversationInDir("session-1", "write the commit message", folder)
		},
		"nairid's own question with instructions": func(s *CursorService, folder string) {
			_, _ = s.ContinueConversationWithSystemPromptInDir("session-1", "write the commit message", "be brief", folder)
		},
		"a start in a folder": func(s *CursorService, folder string) {
			_, _ = s.StartNewConversationInDir("fix the login test", folder)
		},
		"a start in a folder with instructions": func(s *CursorService, folder string) {
			_, _ = s.StartNewConversationWithSystemPromptInDir("fix the login test", "be brief", folder)
		},
	}
	for name, call := range calls {
		for _, model := range []string{"", "sonnet-4"} {
			for _, folder := range []string{jobFolder, ""} {
				t.Run(name+", model "+model+", folder "+folder, func(t *testing.T) {
					client := &folderRecordingCursorClient{}

					call(NewCursorService(client, t.TempDir(), model), folder)

					if len(client.folders) != 1 || client.folders[0] != folder {
						t.Errorf("the client got folders %q, want [%s]", client.folders, folder)
					}
				})
			}
		}
	}
}
