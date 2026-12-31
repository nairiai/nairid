package core

import (
	"errors"
	"fmt"
)

// ErrSessionMissing: the CLI has no saved session with this ID, so it did not run. Only this error may start a
// new session: after a login or usage limit error the session is still there.
type ErrSessionMissing struct {
	SessionID string
	Err       error
}

func (e *ErrSessionMissing) Error() string {
	return fmt.Sprintf("session %s is not on this machine: %v", e.SessionID, e.Err)
}

func (e *ErrSessionMissing) Unwrap() error { return e.Err }

func IsSessionMissing(err error) bool {
	var missing *ErrSessionMissing
	return errors.As(err, &missing)
}
