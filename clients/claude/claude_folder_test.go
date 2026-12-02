package claude

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"nairid/clients"
)

func TestAFollowUpInAJobFolderThatIsGoneFailsAndRunsNowhereElse(t *testing.T) {
	argsFile := installRecordingClaude(t)
	gone := filepath.Join(t.TempDir(), "acme-api")

	_, err := NewClaudeClient("acceptEdits", nil).ContinueSession(
		context.Background(), "session-1", "and run it", &clients.ClaudeOptions{WorkDir: gone}, nil)

	if err == nil {
		t.Fatal("the follow-up in a folder that is gone succeeded, want an error")
	}
	if _, statErr := os.Stat(argsFile); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("claude was started (%v), want it not started anywhere", statErr)
	}
}
