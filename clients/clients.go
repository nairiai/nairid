package clients

import (
	"context"
	"time"
)

// ProgressCallback is called for each NDJSON line read from CLI stdout during execution.
// The line is trimmed of whitespace but not parsed — parsing is done at the service layer.
type ProgressCallback func(line []byte)

// ClaudeOptions contains optional parameters for Claude CLI interactions
type ClaudeOptions struct {
	SystemPrompt    string
	DisallowedTools []string
	Model           string        // Model alias or full name (e.g., "sonnet", "haiku", "opus", "claude-sonnet-4-5-20250929")
	WorkDir         string        // Working directory for the Claude session (e.g., a git worktree path)
	Effort          string        // --effort level (low/medium/high/xhigh/max); empty omits the flag
	SessionTimeout  time.Duration // Kill the run after this long; 0 uses SessionTimeout()
	OutboundDir     string        // The job's folder for files sent to the user; --add-dir outside bypass mode
}

// CursorOptions contains optional parameters for Cursor CLI interactions
type CursorOptions struct {
	SystemPrompt   string
	Model          string
	WorkDir        string        // The job's folder; empty runs Cursor where nairid was started
	SessionTimeout time.Duration // Kill the run after this long; 0 uses SessionTimeout()
}

// CodexOptions contains optional parameters for Codex CLI interactions
type CodexOptions struct {
	Model          string        // GPT-5 or other model
	Sandbox        string        // "workspace-write", "danger-full-access", "read-only"
	WebSearch      bool          // Enable --search flag
	Effort         string        // model_reasoning_effort (low/medium/high/xhigh/max/ultra); empty omits the override
	WorkDir        string        // The job's folder; empty uses the folder the client was made with
	SessionTimeout time.Duration // Kill the run after this long; 0 uses SessionTimeout()
	OutboundDir    string        // The job's folder for files sent to the user; --add-dir outside bypass mode
}

// ClaudeClient defines the interface for Claude CLI interactions
type ClaudeClient interface {
	StartNewSession(ctx context.Context, prompt string, options *ClaudeOptions, onLine ProgressCallback) (string, error)
	ContinueSession(ctx context.Context, sessionID, prompt string, options *ClaudeOptions, onLine ProgressCallback) (string, error)
}

// CursorClient defines the interface for Cursor CLI interactions
type CursorClient interface {
	StartNewSession(ctx context.Context, prompt string, options *CursorOptions) (string, error)
	ContinueSession(ctx context.Context, sessionID, prompt string, options *CursorOptions) (string, error)
}

// CodexClient defines the interface for Codex CLI interactions
type CodexClient interface {
	StartNewSession(ctx context.Context, prompt string, options *CodexOptions, onLine ProgressCallback) (string, error)
	ContinueSession(ctx context.Context, threadID, prompt string, options *CodexOptions, onLine ProgressCallback) (string, error)
}

// OpenCodeOptions contains optional parameters for OpenCode CLI interactions
type OpenCodeOptions struct {
	Model          string        // Model in provider/model format (e.g., "anthropic/claude-3-5-sonnet")
	WorkDir        string        // Working directory for the OpenCode session (e.g., a git worktree path)
	Effort         string        // --variant name (low/medium/high/xhigh/max); empty omits the flag
	SessionTimeout time.Duration // Kill the run after this long; 0 uses SessionTimeout()
}

// OpenCodeClient defines the interface for OpenCode CLI interactions
type OpenCodeClient interface {
	StartNewSession(ctx context.Context, prompt string, options *OpenCodeOptions, onLine ProgressCallback) (string, error)
	ContinueSession(ctx context.Context, sessionID, prompt string, options *OpenCodeOptions, onLine ProgressCallback) (string, error)
}

// RunTimeout is how long one Claude run may take. Nil options get the default.
func (o *ClaudeOptions) RunTimeout() time.Duration {
	if o == nil {
		return SessionTimeout()
	}
	return SessionTimeoutOr(o.SessionTimeout)
}

func (o *CursorOptions) RunTimeout() time.Duration {
	if o == nil {
		return SessionTimeout()
	}
	return SessionTimeoutOr(o.SessionTimeout)
}

func (o *CodexOptions) RunTimeout() time.Duration {
	if o == nil {
		return SessionTimeout()
	}
	return SessionTimeoutOr(o.SessionTimeout)
}

func (o *OpenCodeOptions) RunTimeout() time.Duration {
	if o == nil {
		return SessionTimeout()
	}
	return SessionTimeoutOr(o.SessionTimeout)
}
