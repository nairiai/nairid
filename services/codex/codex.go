package codex

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"nairid/clients"
	"nairid/core"
	"nairid/core/log"
	"nairid/services"
)

type CodexService struct {
	codexClient clients.CodexClient
	logDir      string
	model       string
}

func NewCodexService(codexClient clients.CodexClient, logDir, model string) *CodexService {
	return &CodexService{
		codexClient: codexClient,
		logDir:      logDir,
		model:       model,
	}
}

// writeCodexSessionLog writes Codex output to a timestamped log file and returns the filepath
func (c *CodexService) writeCodexSessionLog(rawOutput string) (string, error) {
	if c.logDir == "" {
		return "", nil
	}
	if err := os.MkdirAll(c.logDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create log directory: %w", err)
	}

	timestamp := time.Now().Format("20060102-150405")
	filename := fmt.Sprintf("codex-session-%s.log", timestamp)
	filepath := filepath.Join(c.logDir, filename)

	if err := os.WriteFile(filepath, []byte(rawOutput), 0600); err != nil {
		return "", fmt.Errorf("failed to write log file: %w", err)
	}

	return filepath, nil
}

// CleanupOldLogs removes log files older than the specified number of days
func (c *CodexService) CleanupOldLogs(maxAgeDays int) error {
	if c.logDir == "" {
		return nil
	}
	log.Info("📋 Starting to cleanup old Codex session logs older than %d days", maxAgeDays)

	if maxAgeDays <= 0 {
		return fmt.Errorf("maxAgeDays must be greater than 0")
	}

	files, err := os.ReadDir(c.logDir)
	if err != nil {
		if os.IsNotExist(err) {
			log.Info("📋 Log directory does not exist, nothing to clean up")
			return nil
		}
		return fmt.Errorf("failed to read log directory: %w", err)
	}

	cutoffTime := time.Now().AddDate(0, 0, -maxAgeDays)
	removedCount := 0

	for _, file := range files {
		if file.IsDir() {
			continue
		}

		// Only clean up codex session log files
		if !strings.HasPrefix(file.Name(), "codex-session-") || !strings.HasSuffix(file.Name(), ".log") {
			continue
		}

		filePath := filepath.Join(c.logDir, file.Name())
		info, err := file.Info()
		if err != nil {
			log.Error("Failed to get file info for %s: %v", filePath, err)
			continue
		}

		if info.ModTime().Before(cutoffTime) {
			if err := os.Remove(filePath); err != nil {
				log.Error("Failed to remove old log file %s: %v", filePath, err)
				continue
			}
			removedCount++
		}
	}

	log.Info("📋 Completed successfully - removed %d old Codex session log files", removedCount)
	return nil
}

func (c *CodexService) StartNewConversation(prompt string) (*services.CLIAgentResult, error) {
	return c.StartNewConversationWithOptions(context.Background(), prompt, nil, nil)
}

// deriveCodexOptions creates a final options struct, applying service model if set
func (c *CodexService) deriveCodexOptions(options *clients.CodexOptions) *clients.CodexOptions {
	finalOptions := options
	if c.model != "" {
		if finalOptions == nil {
			finalOptions = &clients.CodexOptions{Model: c.model}
		} else {
			// Create a copy to avoid modifying the original
			finalOptions = &clients.CodexOptions{
				Model:          c.model, // Service model takes precedence
				Sandbox:        finalOptions.Sandbox,
				WebSearch:      finalOptions.WebSearch,
				Effort:         finalOptions.Effort,
				WorkDir:        finalOptions.WorkDir,
				SessionTimeout: finalOptions.SessionTimeout,
				OutboundDir:    finalOptions.OutboundDir,
			}
		}
	}
	return finalOptions
}

// resultOfTurn is ExtractCodexResult, except that an agent that said everything in Slack may end with no text.
func resultOfTurn(ctx context.Context, messages []CodexMessage) (string, error) {
	output, err := ExtractCodexResult(messages)
	completed := slices.ContainsFunc(messages, func(m CodexMessage) bool {
		_, ok := m.(TurnCompletedMessage)
		return ok
	})
	if err != nil && completed && clients.HasSlackMCP(ctx) {
		return "", nil
	}
	return output, err
}

func (c *CodexService) StartNewConversationWithOptions(
	ctx context.Context,
	prompt string,
	options *clients.CodexOptions,
	emitter services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	log.Info("📋 Starting to start new Codex conversation")

	finalOptions := c.deriveCodexOptions(options)

	onLine := services.OnEachLine(ctx, emitter, MapCodexLineToProgress, finishedToolCallsIn)

	rawOutput, err := c.codexClient.StartNewSession(ctx, prompt, finalOptions, onLine)
	if stopped, ok := services.TurnStoppedError(ctx, err, c.sessionIDFromOutput); ok {
		return nil, stopped
	}
	if services.StoppedForShutdown(err) {
		return nil, fmt.Errorf("failed to start new Codex session: %w", err)
	}
	if err != nil {
		log.Error("Failed to start new Codex session: %v", err)
		return nil, c.handleCodexClientError(err, "failed to start new Codex session")
	}

	// Always log the Codex session
	logPath, writeErr := c.writeCodexSessionLog(rawOutput)
	if writeErr != nil {
		log.Error("Failed to write Codex session log: %v", writeErr)
	}

	messages, err := MapCodexOutputToMessages(rawOutput)
	if err != nil {
		log.Error("Failed to parse Codex output: %v", err)

		return nil, &core.ClaudeParseError{ // Reusing Claude parse error for consistency
			Message:     services.UnparsedResponseMessage("codex", logPath),
			LogFilePath: logPath,
			OriginalErr: err,
		}
	}

	threadID := ExtractCodexThreadID(messages)
	output, err := resultOfTurn(ctx, messages)
	if err != nil {
		log.Error("Failed to extract Codex result: %v", err)
		return nil, fmt.Errorf("failed to extract Codex result: %w", err)
	}

	log.Info("📋 Codex response extracted successfully, thread: %s, output length: %d", threadID, len(output))
	result := &services.CLIAgentResult{
		Output:    output,
		SessionID: threadID,
		Usage:     extractCodexUsage(messages, c.effectiveModel(finalOptions)),
	}

	log.Info("📋 Completed successfully - started new Codex conversation with thread: %s", threadID)
	return result, nil
}

// effectiveModel returns the model id used for the just-completed Codex
// session, preferring the per-call options override and falling back to
// the service-level default. Returns empty string if neither is set.
func (c *CodexService) effectiveModel(opts *clients.CodexOptions) string {
	if opts != nil && opts.Model != "" {
		return opts.Model
	}
	return c.model
}

func (c *CodexService) StartNewConversationWithSystemPrompt(
	prompt, systemPrompt string,
) (*services.CLIAgentResult, error) {
	// Codex doesn't have a system prompt option like Claude
	// We prepend it to the prompt instead
	finalPrompt := services.WithInstructions(systemPrompt, prompt)
	log.Info("Prepending system prompt to user prompt with clear delimiters")
	return c.StartNewConversationWithOptions(context.Background(), finalPrompt, nil, nil)
}

func (c *CodexService) StartNewConversationWithDisallowedTools(
	prompt string,
	disallowedTools []string,
) (*services.CLIAgentResult, error) {
	// Codex doesn't have a disallowed tools option
	// Return the conversation without this feature
	return c.StartNewConversationWithOptions(context.Background(), prompt, nil, nil)
}

func (c *CodexService) ContinueConversation(sessionID, prompt string) (*services.CLIAgentResult, error) {
	return c.ContinueConversationWithOptions(context.Background(), sessionID, prompt, nil, nil)
}

func (c *CodexService) ContinueConversationWithSystemPrompt(sessionID, prompt, systemPrompt string) (*services.CLIAgentResult, error) {
	// System prompt persists from turn 1 (prepended into user message), no action needed on continue
	return c.ContinueConversation(sessionID, prompt)
}

// StartNewConversationInDir starts a new conversation in a specific working directory
// Note: Codex does not support custom working directories yet, falls back to default behavior
func (c *CodexService) StartNewConversationInDir(prompt, workDir string) (*services.CLIAgentResult, error) {
	log.Warn("⚠️ Codex does not support custom working directories, ignoring workDir: %s", workDir)
	return c.StartNewConversation(prompt)
}

// StartNewConversationWithSystemPromptInDir starts a new conversation with system prompt in a specific directory
// Note: Codex does not support custom working directories yet, falls back to default behavior
func (c *CodexService) StartNewConversationWithSystemPromptInDir(
	prompt, systemPrompt, workDir string,
) (*services.CLIAgentResult, error) {
	log.Warn("⚠️ Codex does not support custom working directories, ignoring workDir: %s", workDir)
	return c.StartNewConversationWithSystemPrompt(prompt, systemPrompt)
}

func (c *CodexService) ContinueConversationWithSystemPromptInDir(sessionID, prompt, systemPrompt, workDir string) (*services.CLIAgentResult, error) {
	// System prompt persists from turn 1 (prepended into user message), no action needed on continue
	return c.ContinueConversationInDir(sessionID, prompt, workDir)
}

// ContinueConversationInDir continues an existing conversation in a specific directory
func (c *CodexService) ContinueConversationInDir(sessionID, prompt, workDir string) (*services.CLIAgentResult, error) {
	return c.ContinueConversationWithProgress(context.Background(), sessionID, prompt, "", workDir, "", 0, "", nil)
}

func (c *CodexService) ContinueConversationWithOptions(
	ctx context.Context,
	sessionID, prompt string,
	options *clients.CodexOptions,
	emitter services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	log.Info("📋 Starting to continue Codex conversation: %s", sessionID)

	finalOptions := c.deriveCodexOptions(options)

	onLine := services.OnEachLine(ctx, emitter, MapCodexLineToProgress, finishedToolCallsIn)

	rawOutput, err := c.codexClient.ContinueSession(ctx, sessionID, prompt, finalOptions, onLine)
	if stopped, ok := services.TurnStoppedError(ctx, err, c.sessionIDFromOutput); ok {
		return nil, stopped
	}
	if services.StoppedForShutdown(err) {
		return nil, fmt.Errorf("failed to continue Codex session: %w", err)
	}
	if err != nil {
		log.Error("Failed to continue Codex session: %v", err)
		if missing := services.SessionMissingError(err, sessionID, "no rollout found for thread id "+sessionID, `"turn.started"`); missing != nil {
			return nil, missing
		}
		return nil, c.handleCodexClientError(err, "failed to continue Codex session")
	}

	// Always log the Codex session
	logPath, writeErr := c.writeCodexSessionLog(rawOutput)
	if writeErr != nil {
		log.Error("Failed to write Codex session log: %v", writeErr)
	}

	messages, err := MapCodexOutputToMessages(rawOutput)
	if err != nil {
		log.Error("Failed to parse Codex output: %v", err)

		return nil, &core.ClaudeParseError{
			Message:     services.UnparsedResponseMessage("codex", logPath),
			LogFilePath: logPath,
			OriginalErr: err,
		}
	}

	actualThreadID := ExtractCodexThreadID(messages)
	output, err := resultOfTurn(ctx, messages)
	if err != nil {
		log.Error("Failed to extract Codex result: %v", err)
		return nil, fmt.Errorf("failed to extract Codex result: %w", err)
	}

	log.Info("📋 Codex response extracted successfully, thread: %s, output length: %d", actualThreadID, len(output))
	result := &services.CLIAgentResult{
		Output:    output,
		SessionID: actualThreadID,
		Usage:     extractCodexUsage(messages, c.effectiveModel(finalOptions)),
	}

	log.Info("📋 Completed successfully - continued Codex conversation with thread: %s", actualThreadID)
	return result, nil
}

// handleCodexClientError processes errors from Codex client calls.
func (c *CodexService) handleCodexClientError(err error, operation string) error {
	if err == nil {
		return nil
	}

	// Check if this is a Codex command error (reusing Claude error type)
	claudeErr, isClaudeErr := core.IsClaudeCommandErr(err)
	if !isClaudeErr {
		// Not a command error, return original error wrapped
		return fmt.Errorf("%s: %w", operation, err)
	}

	// The output of a run killed at its deadline ends mid-task, so it is not the error.
	if timeoutErr, ok := core.IsSessionTimeout(err); ok {
		return fmt.Errorf("%s: %w", operation, timeoutErr.WithSessionID(c.sessionIDFromOutput(claudeErr.Output)))
	}
	if _, ok := core.IsAgentKilled(err); ok {
		return fmt.Errorf("%s: %w", operation, err)
	}

	// Try to parse the output as Codex messages using internal parsing
	messages, parseErr := MapCodexOutputToMessages(claudeErr.Output)
	if parseErr != nil {
		// If parsing fails, return original error wrapped
		log.Error("Failed to parse Codex output from error: %v", parseErr)
		return fmt.Errorf("%s: %w", operation, err)
	}

	// Try to extract the agent message even from errors
	output, extractErr := ExtractCodexResult(messages)
	if extractErr == nil && output != "" {
		log.Info("✅ Successfully extracted Codex agent message from error: %s", output)
		return fmt.Errorf("%s: %s", operation, output)
	}

	// No agent message found, return original error wrapped
	log.Info("⚠️ No agent message found in Codex command output, returning original error")
	return fmt.Errorf("%s: %w", operation, err)
}

// StartNewConversationWithProgress starts a new conversation with progress streaming.
func (c *CodexService) StartNewConversationWithProgress(
	ctx context.Context,
	prompt, systemPrompt, workDir, effort string,
	sessionTimeout time.Duration,
	outboundDir string,
	emitter services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	finalPrompt := services.WithInstructions(systemPrompt, prompt)
	return c.StartNewConversationWithOptions(ctx, finalPrompt, codexOptionsFor(workDir, effort, sessionTimeout, outboundDir), emitter)
}

// ContinueConversationWithProgress continues a conversation with progress streaming.
func (c *CodexService) ContinueConversationWithProgress(
	ctx context.Context,
	sessionID, prompt, systemPrompt, workDir, effort string,
	sessionTimeout time.Duration,
	outboundDir string,
	emitter services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	// Codex: system prompt persists from turn 1
	return c.ContinueConversationWithOptions(ctx, sessionID, prompt, codexOptionsFor(workDir, effort, sessionTimeout, outboundDir), emitter)
}

func codexOptionsFor(workDir, effort string, sessionTimeout time.Duration, outboundDir string) *clients.CodexOptions {
	if workDir == "" && effort == "" && sessionTimeout == 0 && outboundDir == "" {
		return nil
	}
	return &clients.CodexOptions{WorkDir: workDir, Effort: effort, SessionTimeout: sessionTimeout, OutboundDir: outboundDir}
}

func (c *CodexService) Model() string {
	return c.model
}

// AgentName identifies this service implementation
func (c *CodexService) AgentName() string {
	return "codex"
}

func (c *CodexService) sessionIDFromOutput(output string) string {
	messages, err := MapCodexOutputToMessages(output)
	if err != nil {
		return ""
	}
	return services.SessionIDIfKnown(ExtractCodexThreadID(messages))
}

// RemoveEndedSessions is not done for codex yet: nairid keeps its saved sessions.
func (c *CodexService) RemoveEndedSessions([]string, map[string]bool, time.Time) (int, error) {
	return 0, services.ErrSessionCleanupUnsupported
}
