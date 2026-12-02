package codex

import (
	"context"
	"errors"
	"testing"

	"nairid/clients"
	"nairid/services"
)

func TestCodexServiceGivesTheClientTheJobsFolder(t *testing.T) {
	const jobFolder = "/home/agentrunner/.eksec_worktrees/acme-api/j1"
	calls := map[string]func(*CodexService){
		"a turn that starts": func(s *CodexService) {
			_, _ = s.StartNewConversationWithProgress(context.Background(), "fix the login test", "be brief", jobFolder, "high", 0, nil)
		},
		"a turn that resumes": func(s *CodexService) {
			_, _ = s.ContinueConversationWithProgress(context.Background(), "thread-1", "and the signup test", "", jobFolder, "high", 0, nil)
		},
		"nairid's own question to the session": func(s *CodexService) {
			_, _ = s.ContinueConversationInDir("thread-1", "write the commit message", jobFolder)
		},
		"nairid's own question with instructions": func(s *CodexService) {
			_, _ = s.ContinueConversationWithSystemPromptInDir("thread-1", "write the commit message", "be brief", jobFolder)
		},
		"a start in a folder": func(s *CodexService) {
			_, _ = s.StartNewConversationInDir("fix the login test", jobFolder)
		},
		"a start in a folder with instructions": func(s *CodexService) {
			_, _ = s.StartNewConversationWithSystemPromptInDir("fix the login test", "be brief", jobFolder)
		},
	}
	for name, call := range calls {
		for _, model := range []string{"", "gpt-5.5"} {
			t.Run(name+", model "+model, func(t *testing.T) {
				var got []string
				record := func(options *clients.CodexOptions) (string, error) {
					if options == nil {
						got = append(got, "")
					} else {
						got = append(got, options.WorkDir)
					}
					return "", errors.New("stop here")
				}
				client := &services.MockCodexClient{
					StartNewSessionFunc: func(_ string, options *clients.CodexOptions) (string, error) { return record(options) },
					ContinueSessionFunc: func(_, _ string, options *clients.CodexOptions) (string, error) { return record(options) },
				}

				call(NewCodexService(client, t.TempDir(), model))

				if len(got) != 1 || got[0] != jobFolder {
					t.Errorf("the client got folders %q, want [%s]", got, jobFolder)
				}
			})
		}
	}
}

func TestCodexServiceWithNoFolderPassesTheOptionsOfBefore(t *testing.T) {
	var got []*clients.CodexOptions
	client := &services.MockCodexClient{
		StartNewSessionFunc: func(_ string, options *clients.CodexOptions) (string, error) {
			got = append(got, options)
			return "", errors.New("stop here")
		},
		ContinueSessionFunc: func(_, _ string, options *clients.CodexOptions) (string, error) {
			got = append(got, options)
			return "", errors.New("stop here")
		},
	}
	service := NewCodexService(client, t.TempDir(), "")

	_, _ = service.StartNewConversationWithProgress(context.Background(), "hello", "", "", "", 0, nil)
	_, _ = service.ContinueConversationWithProgress(context.Background(), "thread-1", "hello", "", "", "", 0, nil)
	_, _ = service.ContinueConversationInDir("thread-1", "write the commit message", "")

	if len(got) != 3 {
		t.Fatalf("the client ran %d times, want 3", len(got))
	}
	for i, options := range got {
		if options != nil {
			t.Errorf("call %d got options %+v, want none, so the client starts where nairid was started", i, options)
		}
	}
}
