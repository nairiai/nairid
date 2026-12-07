package claude

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"time"

	"nairid/clients"
	"nairid/core"
	"nairid/core/log"
)

// includeCoAuthoredBy is for Claude Code before 2.0.62, which does not know attribution.
const noAttributionSettings = `{"includeCoAuthoredBy":false,"attribution":{"commit":"","pr":""}}`

// An agent with no repository, or with a Claude Code that can't take the settings, gets nothing new: its tool
// keeps adding its own lines, as before.
func noAttributionArgs(ctx context.Context) []string {
	if !clients.IsRepoMode() || !claudeTakesSettingsJSON(ctx) {
		return nil
	}
	return []string{"--settings", noAttributionSettings}
}

// minClaudeForSettingsJSON is the first Claude Code that reads a --settings value as JSON. 1.0.61 to 1.0.68 read
// it as a file name and older ones do not know --settings: both refuse to start.
var minClaudeForSettingsJSON = [3]int{1, 0, 69}

// minClaudeForOutboundDir is the first Claude Code that knows --add-dir.
var minClaudeForOutboundDir = [3]int{1, 0, 18}

var (
	settingsJSONOnce   sync.Once
	settingsJSONCached bool

	outboundDirOnce   sync.Once
	outboundDirCached bool

	// runClaudeVersion is a package var so tests can stub the version probe.
	runClaudeVersion = clients.CLIVersionProbe("claude")
)

// claudeTakesSettingsJSON reports, once per process, whether the installed Claude Code may be given --settings as
// JSON. If its version can't be read, the settings are left out and the command stays as it was before.
func claudeTakesSettingsJSON(ctx context.Context) bool {
	settingsJSONOnce.Do(func() {
		settingsJSONCached = clients.CLIVersionAtLeast(ctx, "Claude Code", runClaudeVersion, clients.ClaudeCodeVersionLine, minClaudeForSettingsJSON)
		if !settingsJSONCached {
			log.Info("Claude Code is older than 1.0.69 or its version is unknown; --settings is not passed to it, so it may add its own co-author lines to commits and PRs")
		}
	})
	return settingsJSONCached
}

// claudeTakesOutboundDir reports, once per process, whether the installed Claude Code may be given the job's
// outbound folder. If its version can't be read, the folder is left out and the command stays as it was before.
func claudeTakesOutboundDir(ctx context.Context) bool {
	outboundDirOnce.Do(func() {
		outboundDirCached = clients.CLIVersionAtLeast(ctx, "Claude Code", runClaudeVersion, clients.ClaudeCodeVersionLine, minClaudeForOutboundDir)
		if !outboundDirCached {
			log.Info("Claude Code is older than 1.0.18 or its version is unknown; the job's outbound folder is not passed to it")
		}
	})
	return outboundDirCached
}

type ClaudeClient struct {
	permissionMode string
	// allowedTools returns the tools to allow outside bypass mode, read at each launch so it
	// follows MCP config changes. May be nil.
	allowedTools func() []string
}

func NewClaudeClient(permissionMode string, allowedTools func() []string) *ClaudeClient {
	return &ClaudeClient{
		permissionMode: permissionMode,
		allowedTools:   allowedTools,
	}
}

func (c *ClaudeClient) StartNewSession(ctx context.Context, prompt string, options *clients.ClaudeOptions, onLine clients.ProgressCallback) (string, error) {
	log.Info("📋 Starting to create new Claude session")
	args := c.buildPermissionArgs(ctx, options)
	args = append(args, noAttributionArgs(ctx)...)
	args = append(args,
		"--verbose",
		"--output-format", "stream-json",
		"-p",
	)
	promptArgs, promptStdin := clients.ApplyPrompt(prompt)
	args = append(args, promptArgs...)

	args = appendOptionArgs(args, options)

	log.Info("Claude command: %s", clients.ArgsForLog(args, prompt))

	timeout := options.RunTimeout()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := c.buildCommand(ctx, options, args)
	if promptStdin != nil {
		cmd.Stdin = promptStdin
	}

	log.Info("Running Claude command (timeout: %s)", timeout)
	result, err := clients.RunCommandStreaming(ctx, cmd, onLine)
	if err != nil {
		return "", handleCommandError(ctx, err, "Claude", timeout)
	}

	log.Info("Claude command completed successfully, outputLength: %d", len(result))
	log.Info("📋 Completed successfully - created new Claude session")
	return result, nil
}

// appendOptionArgs adds the per-session flags shared by new and resumed sessions.
func appendOptionArgs(args []string, options *clients.ClaudeOptions) []string {
	if options == nil {
		return args
	}
	if options.Model != "" {
		args = append(args, "--model", options.Model)
	}
	if options.Effort != "" {
		args = append(args, "--effort", options.Effort)
	}
	if options.SystemPrompt != "" {
		args = append(args, "--append-system-prompt", options.SystemPrompt)
	}
	if len(options.DisallowedTools) > 0 {
		args = append(args, "--disallowedTools", strings.Join(options.DisallowedTools, " "))
	}
	return args
}

func (c *ClaudeClient) ContinueSession(ctx context.Context, sessionID, prompt string, options *clients.ClaudeOptions, onLine clients.ProgressCallback) (string, error) {
	log.Info("📋 Starting to continue Claude session: %s", sessionID)
	args := c.buildPermissionArgs(ctx, options)
	args = append(args, noAttributionArgs(ctx)...)
	args = append(args,
		"--verbose",
		"--output-format", "stream-json",
		"--resume", sessionID,
		"-p",
	)
	promptArgs, promptStdin := clients.ApplyPrompt(prompt)
	args = append(args, promptArgs...)

	args = appendOptionArgs(args, options)

	log.Info("Claude command: %s", clients.ArgsForLog(args, prompt))

	timeout := options.RunTimeout()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := c.buildCommand(ctx, options, args)
	if promptStdin != nil {
		cmd.Stdin = promptStdin
	}

	log.Info("Running Claude command (timeout: %s)", timeout)
	result, err := clients.RunCommandStreaming(ctx, cmd, onLine)
	if err != nil {
		return "", handleCommandError(ctx, err, "Claude", timeout)
	}

	log.Info("Claude command completed successfully, outputLength: %d", len(result))
	log.Info("📋 Completed successfully - continued Claude session")
	return result, nil
}

// buildPermissionArgs returns the CLI args for the configured permission mode.
// When bypassPermissions is set, we use --dangerously-skip-permissions instead of
// --permission-mode bypassPermissions because the latter causes Claude Code to
// revert file edits on session exit.
func (c *ClaudeClient) buildPermissionArgs(ctx context.Context, options *clients.ClaudeOptions) []string {
	if c.permissionMode == "bypassPermissions" {
		return []string{"--dangerously-skip-permissions"}
	}
	args := []string{"--permission-mode", c.permissionMode}
	if options != nil && options.OutboundDir != "" && claudeTakesOutboundDir(ctx) {
		args = append(args, "--add-dir", options.OutboundDir)
	}
	if c.allowedTools == nil {
		return args
	}
	if allowed := c.allowedTools(); len(allowed) > 0 {
		args = append(args, "--allowedTools", strings.Join(allowed, " "))
	}
	return args
}

// handleCommandError converts a clients.CommandError to a core.ErrClaudeCommandErr,
// including timeout detection via context deadline.
func handleCommandError(ctx context.Context, err error, agentName string, timeout time.Duration) error {
	var cmdErr *clients.CommandError
	if errors.As(err, &cmdErr) {
		if ctx.Err() == context.DeadlineExceeded {
			log.Error("⏰ %s session timed out after %s", agentName, timeout)
			return &core.ErrClaudeCommandErr{
				Agent:  agentName,
				Err:    &core.ErrSessionTimeout{Timeout: timeout, Err: cmdErr.Err},
				Output: cmdErr.Output,
			}
		}
		return &core.ErrClaudeCommandErr{
			Agent:  agentName,
			Err:    cmdErr.Err,
			Output: cmdErr.Output,
		}
	}
	return err
}

// buildCommand creates the appropriate exec.Cmd with context based on options
func (c *ClaudeClient) buildCommand(ctx context.Context, options *clients.ClaudeOptions, args []string) *exec.Cmd {
	if options != nil && options.WorkDir != "" {
		log.Info("Using working directory: %s", options.WorkDir)
		return clients.BuildAgentCommandWithContextAndWorkDir(ctx, options.WorkDir, "claude", args...)
	}
	return clients.BuildAgentCommandWithContext(ctx, "claude", args...)
}
