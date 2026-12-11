package services

import (
	"strings"
	"testing"
)

func TestUnparsedResponseMessageNamesTheSessionLogOnlyWhenThereIsOne(t *testing.T) {
	stored := UnparsedResponseMessage("claude", "/logs/claude-session-1.log")
	if !strings.HasSuffix(stored, "stored the response in /logs/claude-session-1.log") {
		t.Errorf("with a session log: %q", stored)
	}

	notStored := UnparsedResponseMessage("claude", "")
	if !strings.Contains(notStored, "not stored") || !strings.Contains(notStored, "NAIRI_LOG_FILES") {
		t.Errorf("with log files off: %q", notStored)
	}
}
