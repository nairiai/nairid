package services

import (
	"errors"
	"testing"

	"nairid/core"
)

func TestSessionMissingError(t *testing.T) {
	const notice, ranMark = "No conversation found with session ID: s1", `"type":"assistant"`
	for output, want := range map[string]bool{
		`{"type":"result","is_error":true,"errors":["` + notice + `"]}`:       true,
		`{"type":"result","is_error":true,"result":"Please run /login"}`:      false,
		`{"type":"assistant","message":"the log says ` + notice + `, so..."}`: false,
	} {
		err := &core.ErrClaudeCommandErr{Agent: "Claude", Err: errors.New("exit status 1"), Output: output}
		if got := core.IsSessionMissing(SessionMissingError(err, "s1", notice, ranMark)); got != want {
			t.Errorf("%s: missing = %v", output, got)
		}
	}
	if SessionMissingError(nil, "s1", notice, ranMark) != nil {
		t.Error("no error became one")
	}
}
