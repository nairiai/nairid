package claude

import (
	"context"
	"encoding/json"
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

type ClaudeService struct {
	claudeClient    clients.ClaudeClient
	logDir          string
	model           string
	agentsApiClient *clients.AgentsApiClient
	envManager      EnvManager
}

// EnvManager defines the interface for environment variable management
type EnvManager interface {
	Set(key, value string) error
}

func NewClaudeService(
	claudeClient clients.ClaudeClient,
	logDir string,
	model string,
	agentsApiClient *clients.AgentsApiClient,
	envManager EnvManager,
) *ClaudeService {
	return &ClaudeService{
		claudeClient:    claudeClient,
		logDir:          logDir,
		model:           model,
		agentsApiClient: agentsApiClient,
		envManager:      envManager,
	}
}

// writeClaudeSessionLog writes Claude output to a timestamped log file and returns the filepath
func (c *ClaudeService) writeClaudeSessionLog(rawOutput string) (string, error) {
	if c.logDir == "" {
		return "", nil
	}
	if err := os.MkdirAll(c.logDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create log directory: %w", err)
	}

	timestamp := time.Now().Format("20060102-150405")
	filename := fmt.Sprintf("claude-session-%s.log", timestamp)
	filepath := filepath.Join(c.logDir, filename)

	if err := os.WriteFile(filepath, []byte(rawOutput), 0600); err != nil {
		return "", fmt.Errorf("failed to write log file: %w", err)
	}

	return filepath, nil
}

// CleanupOldLogs removes log files older than the specified number of days
func (c *ClaudeService) CleanupOldLogs(maxAgeDays int) error {
	if c.logDir == "" {
		return nil
	}
	log.Info("📋 Starting to cleanup old Claude session logs older than %d days", maxAgeDays)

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

		// Only clean up claude session log files
		if !strings.HasPrefix(file.Name(), "claude-session-") || !strings.HasSuffix(file.Name(), ".log") {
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

	log.Info("📋 Completed successfully - removed %d old Claude session log files", removedCount)
	return nil
}

// mergeOptions merges the service model with provided options
func (c *ClaudeService) mergeOptions(options *clients.ClaudeOptions) *clients.ClaudeOptions {
	merged := &clients.ClaudeOptions{}

	if options != nil {
		*merged = *options
	}

	// Only set model if not already specified in options and service has a model
	if merged.Model == "" && c.model != "" {
		merged.Model = c.model
	}

	return merged
}

func (c *ClaudeService) StartNewConversation(prompt string) (*services.CLIAgentResult, error) {
	return c.StartNewConversationWithOptions(context.Background(), prompt, nil, nil)
}

func (c *ClaudeService) StartNewConversationWithOptions(
	ctx context.Context,
	prompt string,
	options *clients.ClaudeOptions,
	emitter services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	log.Info("📋 Starting to start new Claude conversation")

	// Merge service model with options
	mergedOptions := c.mergeOptions(options)

	// Create progress callback if emitter is set
	var onLine clients.ProgressCallback
	if emitter != nil {
		tracker := NewClaudeProgressTracker()
		onLine = func(line []byte) {
			if progress := tracker.MapLine(line); progress != nil {
				emitter(*progress)
			}
		}
	}

	rawOutput, err := c.claudeClient.StartNewSession(ctx, prompt, mergedOptions, onLine)
	if stopped, ok := services.TurnStoppedError(ctx, err, c.sessionIDFromOutput); ok {
		return nil, stopped
	}
	if services.StoppedForShutdown(err) {
		return nil, fmt.Errorf("failed to start new Claude session: %w", err)
	}
	if err != nil {
		log.Error("Failed to start new Claude session: %v", err)
		handledErr := c.handleClaudeClientError(err, "failed to start new Claude session")

		// Check if this is actually a successful response despite CLI exit code
		if successResp, ok := core.IsClaudeCLISuccessfulResponse(handledErr); ok {
			log.Info("📋 Recovered successful response from CLI error, session: %s", successResp.SessionID)
			return &services.CLIAgentResult{
				Output:    successResp.Result,
				SessionID: successResp.SessionID,
			}, nil
		}

		return nil, handledErr
	}

	// Always log the Claude session
	logPath, writeErr := c.writeClaudeSessionLog(rawOutput)
	if writeErr != nil {
		log.Error("Failed to write Claude session log: %v", writeErr)
	}

	log.Info("Raw Claude output length=%d bytes, logPath=%s", len(rawOutput), logPath)

	messages, err := services.MapClaudeOutputToMessages(rawOutput)
	if err != nil {
		log.Error("Failed to parse Claude output: %v", err)

		return nil, &core.ClaudeParseError{
			Message:     services.UnparsedResponseMessage("claude", logPath),
			LogFilePath: logPath,
			OriginalErr: err,
		}
	}

	sessionID := c.extractSessionID(messages)
	output, err := c.extractClaudeResult(messages)
	if err != nil {
		log.Error("Failed to extract Claude result: %v", err)
		return nil, fmt.Errorf("failed to extract Claude result: %w", err)
	}

	log.Info("Parsed %d messages from StartNewConversation", len(messages))
	log.Info("📋 Claude response extracted successfully, session: %s, output length: %d", sessionID, len(output))
	result := &services.CLIAgentResult{
		Output:    output,
		SessionID: sessionID,
		Usage:     extractClaudeUsage(messages),
	}

	log.Info("📋 Completed successfully - started new Claude conversation with session: %s", sessionID)
	return result, nil
}

func (c *ClaudeService) StartNewConversationWithSystemPrompt(
	prompt, systemPrompt string,
) (*services.CLIAgentResult, error) {
	return c.StartNewConversationWithOptions(context.Background(), prompt, &clients.ClaudeOptions{
		SystemPrompt: systemPrompt,
	}, nil)
}

func (c *ClaudeService) StartNewConversationWithDisallowedTools(
	prompt string,
	disallowedTools []string,
) (*services.CLIAgentResult, error) {
	return c.StartNewConversationWithOptions(context.Background(), prompt, &clients.ClaudeOptions{
		DisallowedTools: disallowedTools,
	}, nil)
}

func (c *ClaudeService) ContinueConversation(sessionID, prompt string) (*services.CLIAgentResult, error) {
	return c.ContinueConversationWithOptions(context.Background(), sessionID, prompt, nil, nil)
}

func (c *ClaudeService) ContinueConversationWithSystemPrompt(sessionID, prompt, systemPrompt string) (*services.CLIAgentResult, error) {
	return c.ContinueConversationWithOptions(context.Background(), sessionID, prompt, &clients.ClaudeOptions{
		SystemPrompt: systemPrompt,
	}, nil)
}

// StartNewConversationInDir starts a new conversation in a specific working directory
func (c *ClaudeService) StartNewConversationInDir(prompt, workDir string) (*services.CLIAgentResult, error) {
	return c.StartNewConversationWithOptions(context.Background(), prompt, &clients.ClaudeOptions{
		WorkDir: workDir,
	}, nil)
}

// StartNewConversationWithSystemPromptInDir starts a new conversation with system prompt in a specific directory
func (c *ClaudeService) StartNewConversationWithSystemPromptInDir(
	prompt, systemPrompt, workDir string,
) (*services.CLIAgentResult, error) {
	return c.StartNewConversationWithOptions(context.Background(), prompt, &clients.ClaudeOptions{
		SystemPrompt: systemPrompt,
		WorkDir:      workDir,
	}, nil)
}

// ContinueConversationInDir continues an existing conversation in a specific directory
func (c *ClaudeService) ContinueConversationInDir(sessionID, prompt, workDir string) (*services.CLIAgentResult, error) {
	return c.ContinueConversationWithOptions(context.Background(), sessionID, prompt, &clients.ClaudeOptions{
		WorkDir: workDir,
	}, nil)
}

func (c *ClaudeService) ContinueConversationWithSystemPromptInDir(sessionID, prompt, systemPrompt, workDir string) (*services.CLIAgentResult, error) {
	return c.ContinueConversationWithOptions(context.Background(), sessionID, prompt, &clients.ClaudeOptions{
		SystemPrompt: systemPrompt,
		WorkDir:      workDir,
	}, nil)
}

func (c *ClaudeService) ContinueConversationWithOptions(
	ctx context.Context,
	sessionID, prompt string,
	options *clients.ClaudeOptions,
	emitter services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	log.Info("📋 Starting to continue Claude conversation: %s", sessionID)

	// Merge service model with options
	mergedOptions := c.mergeOptions(options)

	// Create progress callback if emitter is set
	var onLine clients.ProgressCallback
	if emitter != nil {
		tracker := NewClaudeProgressTracker()
		onLine = func(line []byte) {
			if progress := tracker.MapLine(line); progress != nil {
				emitter(*progress)
			}
		}
	}

	rawOutput, err := c.claudeClient.ContinueSession(ctx, sessionID, prompt, mergedOptions, onLine)
	if stopped, ok := services.TurnStoppedError(ctx, err, c.sessionIDFromOutput); ok {
		return nil, stopped
	}
	if services.StoppedForShutdown(err) {
		return nil, fmt.Errorf("failed to continue Claude session: %w", err)
	}
	if err != nil {
		log.Error("Failed to continue Claude session: %v", err)
		handledErr := c.handleClaudeClientError(err, "failed to continue Claude session")

		// Check if this is actually a successful response despite CLI exit code
		if successResp, ok := core.IsClaudeCLISuccessfulResponse(handledErr); ok {
			log.Info("📋 Recovered successful response from CLI error, session: %s", successResp.SessionID)
			return &services.CLIAgentResult{
				Output:    successResp.Result,
				SessionID: successResp.SessionID,
			}, nil
		}

		return nil, handledErr
	}

	// Always log the Claude session
	logPath, writeErr := c.writeClaudeSessionLog(rawOutput)
	if writeErr != nil {
		log.Error("Failed to write Claude session log: %v", writeErr)
	}

	log.Info("Raw Claude output length=%d bytes, logPath=%s", len(rawOutput), logPath)

	messages, err := services.MapClaudeOutputToMessages(rawOutput)
	if err != nil {
		log.Error("Failed to parse Claude output: %v", err)

		return nil, &core.ClaudeParseError{
			Message:     services.UnparsedResponseMessage("claude", logPath),
			LogFilePath: logPath,
			OriginalErr: err,
		}
	}

	actualSessionID := c.extractSessionID(messages)
	output, err := c.extractClaudeResult(messages)
	if err != nil {
		log.Error("Failed to extract Claude result: %v", err)
		return nil, fmt.Errorf("failed to extract Claude result: %w", err)
	}

	log.Info("Parsed %d messages from ContinueConversation", len(messages))
	log.Info("📋 Claude response extracted successfully, session: %s, output length: %d", actualSessionID, len(output))
	result := &services.CLIAgentResult{
		Output:    output,
		SessionID: actualSessionID,
		Usage:     extractClaudeUsage(messages),
	}

	log.Info("📋 Completed successfully - continued Claude conversation with session: %s", actualSessionID)
	return result, nil
}

func (c *ClaudeService) extractSessionID(messages []services.ClaudeMessage) string {
	if sid := sessionIDFromInitOrResult(messages); sid != "" {
		return sid
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if sid := messages[i].GetSessionID(); sid != "" {
			return sid
		}
	}
	return "unknown"
}

// isRealUserMessage checks if a UserMessage is real human input (not a tool_result message).
// Real user messages have Content as a JSON string, while tool_result messages have Content as an array.
func isRealUserMessage(userMsg services.UserMessage) bool {
	// Try to unmarshal as string first (real user input)
	var simpleContent string
	if err := json.Unmarshal(userMsg.Message.Content, &simpleContent); err == nil {
		return true
	}

	// Check if contains tool_result type
	contentStr := string(userMsg.Message.Content)
	return !strings.Contains(contentStr, `"type":"tool_result"`)
}

// extractClaudeResult returns the answer. A message that joined the turn after Claude had answered gets an answer
// of its own, so then there are several, and all are kept.
func (c *ClaudeService) extractClaudeResult(messages []services.ClaudeMessage) (string, error) {
	var answers []string
	for _, part := range splitAtLateMessages(messages) {
		answer, err := c.extractAnswer(part)
		if err != nil {
			return "", err
		}
		answers = append(answers, answer)
	}
	return strings.Join(answers, "\n\n"), nil
}

// splitAtLateMessages starts a new part at each message Claude read after a result.
func splitAtLateMessages(messages []services.ClaudeMessage) [][]services.ClaudeMessage {
	var parts [][]services.ClaudeMessage
	start, answered := 0, false
	for i, message := range messages {
		switch m := message.(type) {
		case services.ResultMessage:
			answered = true
		case services.UserMessage:
			if answered && m.IsReplay {
				parts = append(parts, messages[start:i])
				start, answered = i, false
			}
		}
	}
	return append(parts, messages[start:])
}

func (c *ClaudeService) extractAnswer(messages []services.ClaudeMessage) (string, error) {
	// First priority: Look for ExitPlanMode messages (highest priority)
	for i := len(messages) - 1; i >= 0; i-- {
		if exitPlanMsg, ok := messages[i].(services.ExitPlanModeMessage); ok {
			plan := exitPlanMsg.GetPlan()
			if plan != "" {
				return plan, nil
			}
		}
	}

	// Track last result message to compare with assistant content later
	var resultText string
	// Second priority: Look for result message type
	for i := len(messages) - 1; i >= 0; i-- {
		if resultMsg, ok := messages[i].(services.ResultMessage); ok {
			if resultMsg.Result != "" {
				resultText = resultMsg.Result
				break
			}
		}
	}

	// Third priority: Collect last two assistant messages with text content
	// Strategy: Get the last two unique assistant messages, compare their sizes
	// If the first is significantly larger than the second, include both (detailed + summary)
	// Otherwise, include only the last message
	const (
		sizeDifferenceThreshold = 5.0 // First message must be 5x larger than second to include both
	)

	type assistantText struct {
		messageID string
		text      string
	}

	var assistantMessages []assistantText
	lastUserIndex := -1

	// Find the last REAL user message (skip tool_result messages)
	for i := len(messages) - 1; i >= 0; i-- {
		if userMsg, ok := messages[i].(services.UserMessage); ok {
			if isRealUserMessage(userMsg) {
				lastUserIndex = i
				break
			}
		}
	}

	// Collect all assistant messages with text content (skip tool_use-only messages)
	for i := lastUserIndex + 1; i < len(messages); i++ {
		if assistantMsg, ok := messages[i].(services.AssistantMessage); ok {
			for _, contentRaw := range assistantMsg.Message.Content {
				var contentItem struct {
					Type string `json:"type"`
					Text string `json:"text,omitempty"`
				}
				if err := json.Unmarshal(contentRaw, &contentItem); err == nil {
					if contentItem.Type == "text" && contentItem.Text != "" {
						assistantMessages = append(assistantMessages, assistantText{
							messageID: assistantMsg.Message.ID,
							text:      contentItem.Text,
						})
					}
				}
			}
		}
	}

	if len(assistantMessages) == 0 {
		if resultText != "" {
			return resultText, nil
		}
		return "(agent returned no response)", nil
	}

	// Get the last two unique assistant messages
	var lastTwo []string
	seenMessageIDs := make(map[string]bool)

	// Scan backwards to get last two unique message IDs
	for i := len(assistantMessages) - 1; i >= 0 && len(lastTwo) < 2; i-- {
		msgID := assistantMessages[i].messageID
		if !seenMessageIDs[msgID] {
			seenMessageIDs[msgID] = true
			lastTwo = append([]string{assistantMessages[i].text}, lastTwo...) // prepend to maintain order
		}
	}

	// Decision logic based on number of messages and size comparison
	if len(lastTwo) == 1 {
		// Only one assistant message - return it
		if resultText != "" {
			if len(resultText) >= len(lastTwo[0]) {
				return resultText, nil
			}
		}
		return lastTwo[0], nil
	}

	// Two messages: compare sizes
	firstLen := len(lastTwo[0])
	secondLen := len(lastTwo[1])

	if firstLen > secondLen*int(sizeDifferenceThreshold) {
		// First message is significantly larger (5x+) - likely detailed content followed by brief summary
		// Example: 10KB table breakdown + "Perfect! 60 columns" → return both
		assistantOutput := strings.Join(lastTwo, "\n\n")
		if resultText != "" {
			if len(resultText) >= len(assistantOutput) {
				return resultText, nil
			}
		}
		return assistantOutput, nil
	}

	// Messages are similar in size - return only the last one
	// Example: Two similar-sized summaries → return the final one
	assistantOutput := lastTwo[1]
	if resultText != "" {
		if len(resultText) >= len(assistantOutput) {
			return resultText, nil
		}
	}
	return assistantOutput, nil
}

// handleClaudeClientError processes errors from Claude client calls.
// If the error is a Claude command error, it attempts to extract the assistant message
// and returns a new error with the clean message. Otherwise, returns the original error.
func (c *ClaudeService) handleClaudeClientError(err error, operation string) error {
	if err == nil {
		return nil
	}

	// Check if this is a Claude command error
	claudeErr, isClaudeErr := core.IsClaudeCommandErr(err)
	if !isClaudeErr {
		// Not a Claude command error, return original error wrapped
		return fmt.Errorf("%s: %w", operation, err)
	}

	// Try to parse the output as Claude messages using internal parsing
	messages, parseErr := services.MapClaudeOutputToMessages(claudeErr.Output)
	if parseErr != nil {
		// If parsing fails, return original error wrapped
		log.Error("Failed to parse Claude output from error: %v", parseErr)
		return fmt.Errorf("%s: %w", operation, err)
	}

	// A message that joined after an answer is judged on its own: the answer before it is not its answer.
	parts := splitAtLateMessages(messages)
	if len(parts) > 1 {
		return c.handleLateMessageError(err, operation, messages, parts)
	}
	return c.errorOfAnswer(err, operation, messages, messages)
}

// handleLateMessageError keeps the answers Claude gave before the message the run ended on.
func (c *ClaudeService) handleLateMessageError(
	err error, operation string, messages []services.ClaudeMessage, parts [][]services.ClaudeMessage,
) error {
	last := len(parts) - 1
	var answers []string
	var answered []int
	read := 0
	for _, part := range parts[:last] {
		first := read
		read += countReplays(part)
		if !endedWell(part) {
			continue
		}
		answer, answerErr := c.extractAnswer(part)
		if answerErr != nil {
			continue
		}
		answers = append(answers, answer)
		for place := first; place < read; place++ {
			answered = append(answered, place)
		}
	}
	lastErr := fmt.Errorf("%s: %w", operation, err)
	if _, timedOut := core.IsSessionTimeout(err); timedOut || hasResult(parts[last]) {
		lastErr = c.errorOfAnswer(err, operation, messages, parts[last])
	}
	if success, ok := core.IsClaudeCLISuccessfulResponse(lastErr); ok {
		success.Result = strings.Join(append(answers, success.Result), "\n\n")
		return success
	}
	if len(answers) == 0 {
		return lastErr
	}
	return &core.ErrPartlyAnswered{Answer: strings.Join(answers, "\n\n"), Answered: answered, Err: lastErr}
}

func countReplays(messages []services.ClaudeMessage) (count int) {
	for _, message := range messages {
		if user, ok := message.(services.UserMessage); ok && user.IsReplay {
			count++
		}
	}
	return count
}

func hasResult(messages []services.ClaudeMessage) bool {
	return slices.ContainsFunc(messages, func(message services.ClaudeMessage) bool {
		_, ok := message.(services.ResultMessage)
		return ok
	})
}

// endedWell reports whether the last result is an answer.
func endedWell(messages []services.ClaudeMessage) bool {
	for i := len(messages) - 1; i >= 0; i-- {
		if result, ok := messages[i].(services.ResultMessage); ok {
			return !result.IsError && result.Result != ""
		}
	}
	return false
}

// errorOfAnswer reads the outcome of a run that exited with an error from messages, which are all of the run's or
// its last part.
func (c *ClaudeService) errorOfAnswer(err error, operation string, run, messages []services.ClaudeMessage) error {
	// Check if this is actually a successful response despite CLI exit code.
	// Claude CLI can exit non-zero due to bugs in finalization/cleanup even when
	// the response was successful (is_error: false). See:
	// https://github.com/anthropics/claude-code-action/issues/846
	sessionID := c.extractSessionID(run)
	for i := len(messages) - 1; i >= 0; i-- {
		if resultMsg, ok := messages[i].(services.ResultMessage); ok {
			if !resultMsg.IsError && resultMsg.Result != "" {
				log.Info("⚠️ CLI exited non-zero but is_error=false, treating as success. Session: %s", sessionID)
				return &core.ErrClaudeCLISuccessfulResponse{
					Result:    resultMsg.Result,
					SessionID: sessionID,
				}
			}
			break // Only check the last result message
		}
	}

	// A run killed at its deadline has no answer: its last assistant text is a progress
	// note, so neither recover it as a reply nor show it as the error.
	if timeoutErr, ok := core.IsSessionTimeout(err); ok {
		return fmt.Errorf("%s: %w", operation, timeoutErr.WithSessionID(sessionIDFromInitOrResult(run)))
	}

	// Check if CLI crashed mid-stream before emitting a result event.
	// The CLI may have produced valid assistant messages but crashed/died
	// before writing the final {"type":"result",...} JSON event.
	// In this case, we should recover the valid response instead of failing.
	hasResultMessage := false
	for _, msg := range messages {
		if _, ok := msg.(services.ResultMessage); ok {
			hasResultMessage = true
			break
		}
	}

	if !hasResultMessage {
		output, extractErr := c.extractClaudeResult(messages)
		if extractErr == nil && output != "" && output != "(agent returned no response)" {
			log.Info(
				"⚠️ CLI exited non-zero with no result event, "+
					"recovering assistant response. Session: %s",
				sessionID,
			)
			return &core.ErrClaudeCLISuccessfulResponse{
				Result:    output,
				SessionID: sessionID,
			}
		}
	}

	// First priority: Try to extract ExitPlanMode message (highest priority)
	for i := len(messages) - 1; i >= 0; i-- {
		if exitPlanMsg, ok := messages[i].(services.ExitPlanModeMessage); ok {
			plan := exitPlanMsg.GetPlan()
			if plan != "" {
				log.Info("✅ Successfully extracted Claude ExitPlanMode message from error: %s", plan)
				return fmt.Errorf("%s: %s", operation, plan)
			}
		}
	}

	// Second priority: Try to extract the result message (when is_error is true)
	for i := len(messages) - 1; i >= 0; i-- {
		if resultMsg, ok := messages[i].(services.ResultMessage); ok {
			if resultMsg.Result != "" {
				log.Info("✅ Successfully extracted Claude result message from error: %s", resultMsg.Result)
				return fmt.Errorf("%s: %s", operation, resultMsg.Result)
			}
			// The agent's last text would be a progress note here, not the reason.
			if strings.HasPrefix(resultMsg.Subtype, "error") {
				reason := strings.Join(append([]string{resultMsg.Subtype}, resultMsg.Errors...), ": ")
				log.Error("❌ Claude ended without an answer: %s", reason)
				return fmt.Errorf("%s: Claude ended without an answer: %s", operation, reason)
			}
		}
	}

	// Third priority: Fallback to assistant message (existing logic)
	for i := len(messages) - 1; i >= 0; i-- {
		if assistantMsg, ok := messages[i].(services.AssistantMessage); ok {
			for _, contentRaw := range assistantMsg.Message.Content {
				// Parse the content to check if it's a text content item
				var contentItem struct {
					Type string `json:"type"`
					Text string `json:"text,omitempty"`
				}
				if err := json.Unmarshal(contentRaw, &contentItem); err == nil {
					if contentItem.Type == "text" && contentItem.Text != "" {
						log.Info("✅ Successfully extracted Claude assistant message from error: %s", contentItem.Text)
						return fmt.Errorf("%s: %s", operation, contentItem.Text)
					}
				}
			}
		}
	}

	// No assistant message found, return original error wrapped
	log.Info("⚠️ No assistant message found in Claude command output, returning original error")
	return fmt.Errorf("%s: %w", operation, err)
}

// StartNewConversationWithProgress starts a new conversation with progress streaming.
func (c *ClaudeService) StartNewConversationWithProgress(
	ctx context.Context,
	prompt, systemPrompt, workDir, effort string,
	sessionTimeout time.Duration,
	outboundDir string,
	emitter services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	return c.StartNewConversationWithOptions(ctx, prompt, &clients.ClaudeOptions{
		SystemPrompt:   systemPrompt,
		WorkDir:        workDir,
		Effort:         effort,
		SessionTimeout: sessionTimeout,
		OutboundDir:    outboundDir,
	}, emitter)
}

// ContinueConversationWithProgress continues a conversation with progress streaming.
func (c *ClaudeService) ContinueConversationWithProgress(
	ctx context.Context,
	sessionID, prompt, systemPrompt, workDir, effort string,
	sessionTimeout time.Duration,
	outboundDir string,
	emitter services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	return c.ContinueConversationWithOptions(ctx, sessionID, prompt, &clients.ClaudeOptions{
		SystemPrompt:   systemPrompt,
		WorkDir:        workDir,
		Effort:         effort,
		SessionTimeout: sessionTimeout,
		OutboundDir:    outboundDir,
	}, emitter)
}

func (c *ClaudeService) Model() string {
	return c.model
}

// AgentName identifies this service implementation
func (c *ClaudeService) AgentName() string {
	return "claude"
}

func (c *ClaudeService) sessionIDFromOutput(output string) string {
	messages, err := services.MapClaudeOutputToMessages(output)
	if err != nil {
		return ""
	}
	return sessionIDFromInitOrResult(messages)
}

// On --resume, Claude Code prints SessionStart hook events carrying its bootstrap session id
// before it switches to the resumed one; persisting that id makes the next --resume fail with
// "No conversation found with session ID". Only init and result carry the real id.
func sessionIDFromInitOrResult(messages []services.ClaudeMessage) string {
	for i := len(messages) - 1; i >= 0; i-- {
		switch message := messages[i].(type) {
		case services.ResultMessage:
			if message.GetSessionID() != "" {
				return message.GetSessionID()
			}
		case services.SystemMessage:
			if message.Subtype == "init" && message.GetSessionID() != "" {
				return message.GetSessionID()
			}
		}
	}
	return ""
}
