package opencode

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"nairid/clients"
	"nairid/core"
	"nairid/services"
)

func TestOpenCodeService_KeepsTheAnswersOfATurnThatFailedLater(t *testing.T) {
	line := func(text string) string {
		return `{"type":"text","sessionID":"ses_1","part":{"type":"text","text":"` + text + `"}}`
	}
	fail := func(err error) *services.MockOpenCodeClient {
		return &services.MockOpenCodeClient{StartNewSessionFunc: func(string, *clients.OpenCodeOptions) (string, error) {
			return "", &clients.PartlyAnswered{Output: line("first"), Answered: []int{0},
				Err: &core.ErrClaudeCommandErr{Agent: "OpenCode", Err: err, Output: line("half")}}
		}}
	}
	start := func(err error) error {
		_, startErr := NewOpenCodeService(fail(err), t.TempDir(), "").
			StartNewConversationWithProgress(context.Background(), "hi", "", "", "", time.Hour, "", nil)
		return startErr
	}

	err := start(errors.New("out of credit"))
	var partly *core.ErrPartlyAnswered
	if !errors.As(err, &partly) || partly.Answer != "first" || !slices.Equal(partly.Answered, []int{0}) {
		t.Fatalf("err = %#v", err)
	}
	if !strings.Contains(err.Error(), "out of credit") {
		t.Errorf("err = %v", err)
	}

	timeoutErr, ok := core.IsSessionTimeout(start(&core.ErrSessionTimeout{Timeout: time.Hour}))
	if !ok || timeoutErr.SessionID != "ses_1" {
		t.Errorf("timeout = %+v, want one that names the session", timeoutErr)
	}
}
