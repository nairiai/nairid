package services_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"

	"nairid/clients"
	"nairid/core"
	"nairid/core/log"
	"nairid/services"
	"nairid/services/claude"
	"nairid/services/codex"
	"nairid/services/cursor"
	"nairid/services/opencode"
)

// stoppedCursor answers every run as a CLI the shutdown stopped.
type stoppedCursor struct{ err error }

func (c stoppedCursor) StartNewSession(context.Context, string, *clients.CursorOptions) (string, error) {
	return "", c.err
}

func (c stoppedCursor) ContinueSession(context.Context, string, string, *clients.CursorOptions) (string, error) {
	return "", c.err
}

// A CLI the shutdown stopped is a planned stop: no reply from its partial output, and nothing logged as an error.
func TestEveryAgentTakesAShutdownStopAsNoReplyAndNoFailure(t *testing.T) {
	stopped := &core.ErrClaudeCommandErr{
		Agent:  "agent",
		Err:    fmt.Errorf("%w: signal: terminated", clients.ErrStoppedForShutdown),
		Output: `{"type":"assistant","message":{"content":[{"type":"text","text":"Half an answer"}]}}`,
	}
	dir := t.TempDir()
	agents := map[string]services.CLIAgent{
		"claude": claude.NewClaudeService(&services.MockClaudeClient{
			StartNewSessionFunc: func(string, *clients.ClaudeOptions) (string, error) { return "", stopped },
			ContinueSessionFunc: func(_, _ string, _ *clients.ClaudeOptions) (string, error) { return "", stopped },
		}, dir, "", nil, nil),
		"codex": codex.NewCodexService(&services.MockCodexClient{
			StartNewSessionFunc: func(string, *clients.CodexOptions) (string, error) { return "", stopped },
			ContinueSessionFunc: func(_, _ string, _ *clients.CodexOptions) (string, error) { return "", stopped },
		}, dir, ""),
		"cursor": cursor.NewCursorService(stoppedCursor{err: stopped}, dir, ""),
		"opencode": opencode.NewOpenCodeService(&services.MockOpenCodeClient{
			StartNewSessionFunc: func(string, *clients.OpenCodeOptions) (string, error) { return "", stopped },
			ContinueSessionFunc: func(_, _ string, _ *clients.OpenCodeOptions) (string, error) { return "", stopped },
		}, dir, ""),
	}

	var logged bytes.Buffer
	log.SetWriterWithLevel(&logged, slog.LevelInfo)
	t.Cleanup(func() { log.SetWriterWithLevel(os.Stdout, slog.Level(1000)) })

	for name, agent := range agents {
		result, err := agent.StartNewConversation("a task")
		if result != nil || !errors.Is(err, clients.ErrStoppedForShutdown) {
			t.Errorf("%s start returned %+v, %v; want no reply and the shutdown stop", name, result, err)
		}
		result, err = agent.ContinueConversation("session-1", "a task")
		if result != nil || !errors.Is(err, clients.ErrStoppedForShutdown) {
			t.Errorf("%s continue returned %+v, %v; want no reply and the shutdown stop", name, result, err)
		}
	}
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, "level=ERROR") {
			t.Errorf("a shutdown stop was logged as an error: %s", line)
		}
	}
}
