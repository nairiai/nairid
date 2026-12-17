package services

import (
	"context"
	"errors"
	"fmt"
	"time"

	"nairid/clients"
	"nairid/core"
	"nairid/models"
)

// CLIAgentResult represents the result of a CLI agent conversation.
// Cost and Usage fields are optional; harnesses that do not report them
// (e.g. Cursor) leave them nil and the backend persists NULL columns.
type CLIAgentResult struct {
	Output    string
	SessionID string
	Usage     *CLIAgentUsage
}

// CLIAgentUsage holds optional per-message cost and token usage data
// extracted from a CLI harness after a conversation turn completes.
// Every field is a pointer because no single harness populates all of
// them: Cursor reports nothing, Codex cannot report cache writes,
// OpenCode is best-effort, and Claude may omit cost on cache-only
// turns. Use nil to mean "the harness did not report this value" so
// callers can persist NULL rather than a misleading zero/empty value.
type CLIAgentUsage struct {
	CostUSD          *float64
	InputTokens      *int64
	OutputTokens     *int64
	CacheReadTokens  *int64
	CacheWriteTokens *int64
	Model            *string
}

// ProgressEmitter is a callback for emitting progress messages during agent execution
type ProgressEmitter func(progress models.AgentProgressPayload)

// ErrSessionCleanupUnsupported is returned by a CLI agent that does not remove its ended sessions yet.
var ErrSessionCleanupUnsupported = errors.New("this agent CLI does not remove the sessions of ended jobs yet")

// CLIAgent defines the interface for CLI agent operations like Claude Code, Cursor, etc.
type CLIAgent interface {
	// StartNewConversation starts a new conversation with a prompt
	StartNewConversation(prompt string) (*CLIAgentResult, error)

	// StartNewConversationWithSystemPrompt starts a new conversation with both user and system prompts
	StartNewConversationWithSystemPrompt(prompt, systemPrompt string) (*CLIAgentResult, error)

	// StartNewConversationWithDisallowedTools starts a new conversation with specified disallowed tools
	StartNewConversationWithDisallowedTools(prompt string, disallowedTools []string) (*CLIAgentResult, error)

	// ContinueConversation continues an existing conversation
	ContinueConversation(sessionID, prompt string) (*CLIAgentResult, error)

	// ContinueConversationWithSystemPrompt continues an existing conversation with a system prompt
	ContinueConversationWithSystemPrompt(sessionID, prompt, systemPrompt string) (*CLIAgentResult, error)

	// StartNewConversationInDir starts a new conversation in a specific working directory
	StartNewConversationInDir(prompt, workDir string) (*CLIAgentResult, error)

	// StartNewConversationWithSystemPromptInDir starts a new conversation with system prompt in a specific directory
	StartNewConversationWithSystemPromptInDir(prompt, systemPrompt, workDir string) (*CLIAgentResult, error)

	// ContinueConversationInDir continues an existing conversation in a specific directory
	ContinueConversationInDir(sessionID, prompt, workDir string) (*CLIAgentResult, error)

	// ContinueConversationWithSystemPromptInDir continues an existing conversation with a system prompt in a specific directory
	ContinueConversationWithSystemPromptInDir(sessionID, prompt, systemPrompt, workDir string) (*CLIAgentResult, error)

	// StartNewConversationWithProgress runs a turn. Pass effort on every call; a zero sessionTimeout uses the
	// machine default. Cancellation returns ErrTurnStopped and a session deadline ErrSessionTimeout, each with
	// the session ID the CLI had printed. The agent may write to outboundDir, the job's folder for files
	// sent to the user.
	StartNewConversationWithProgress(ctx context.Context, prompt, systemPrompt, workDir, effort string, sessionTimeout time.Duration, outboundDir string, emitter ProgressEmitter) (*CLIAgentResult, error)

	// ContinueConversationWithProgress continues a conversation with progress streaming.
	// Empty systemPrompt, workDir, effort or outboundDir, and a zero sessionTimeout, are ignored.
	ContinueConversationWithProgress(ctx context.Context, sessionID, prompt, systemPrompt, workDir, effort string, sessionTimeout time.Duration, outboundDir string, emitter ProgressEmitter) (*CLIAgentResult, error)

	// Model returns the model this agent was started with, after agent defaults
	// are applied. Empty when the CLI picks its own default.
	Model() string

	// CleanupOldLogs removes old log files based on age
	CleanupOldLogs(maxAgeDays int) error

	// RemoveEndedSessions removes the CLI's own saved sessions of job folders directly under one of jobBases
	// (the worktree folder and the job folder root) whose job is not in activeJobIDs and that have not
	// changed since modifiedBefore. nairid never resumes the session of an ended job: a later message in its
	// thread starts a new one. A CLI that cannot do this yet returns ErrSessionCleanupUnsupported.
	RemoveEndedSessions(jobBases []string, activeJobIDs map[string]bool, modifiedBefore time.Time) (int, error)

	// AgentName returns the identifier for the concrete agent implementation
	// (e.g., "claude" or "cursor") so callers can adapt behavior per agent
	AgentName() string
}

// StoppedForShutdown reports whether the agent CLI was stopped because nairid is shutting down. The stop is planned:
// it is no failure to log, and the CLI's partial output is no reply, since the turn runs again after the restart.
func StoppedForShutdown(err error) bool {
	return errors.Is(err, clients.ErrStoppedForShutdown)
}

// Claude exits 0 after SIGINT and Codex exits 1, so the context, not the exit code, says a run
// was stopped. A run that hit its timeout is not a stop.
func TurnStoppedError(
	ctx context.Context,
	err error,
	sessionIDFromOutput func(output string) string,
) (*core.ErrTurnStopped, bool) {
	if err == nil || ctx.Err() != context.Canceled {
		return nil, false
	}
	sessionID := ""
	if commandErr, ok := core.IsClaudeCommandErr(err); ok {
		sessionID = sessionIDFromOutput(commandErr.Output)
	}
	return &core.ErrTurnStopped{SessionID: sessionID}, true
}

// The CLI output parsers answer "unknown" when no line carried a session id.
func SessionIDIfKnown(sessionID string) string {
	if sessionID == "unknown" {
		return ""
	}
	return sessionID
}

// UnparsedResponseMessage says what happened to a CLI response nairid could not parse. With log files off
// there is no session log to point to.
func UnparsedResponseMessage(cli, sessionLogPath string) string {
	if sessionLogPath == "" {
		return fmt.Sprintf("couldn't parse %s response, and it was not stored because log files are off (NAIRI_LOG_FILES)", cli)
	}
	return fmt.Sprintf("couldn't parse %s response and instead stored the response in %s", cli, sessionLogPath)
}
