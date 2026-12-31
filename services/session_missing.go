package services

import (
	"strings"

	"nairid/core"
)

// SessionMissingError is err as core.ErrSessionMissing when a resume failed because the CLI has no such session.
// notice is what the CLI prints then. ranMark is in the output of every run that reached the model, whose
// answer could quote the notice.
func SessionMissingError(err error, sessionID, notice, ranMark string) error {
	if err == nil || !strings.Contains(err.Error(), notice) || strings.Contains(err.Error(), ranMark) {
		return nil
	}
	return &core.ErrSessionMissing{SessionID: sessionID, Err: err}
}
