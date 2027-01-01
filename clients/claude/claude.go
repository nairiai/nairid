package claude

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"

	"nairid/clients"
	"nairid/clients/agentcmd"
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

// minClaudeForAccountSwitch is the first Claude Code that knows --allow-account-switch.
var minClaudeForAccountSwitch = [3]int{2, 1, 341}

var (
	settingsJSONOnce   sync.Once
	settingsJSONCached bool

	outboundDirOnce   sync.Once
	outboundDirCached bool

	accountSwitchOnce   sync.Once
	accountSwitchCached bool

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

// accountSwitchArgs lets a resumed session go on after the agent's Claude login changed. Without the flag,
// newer Claude Code stops there, which would end every open conversation.
func accountSwitchArgs(ctx context.Context) []string {
	accountSwitchOnce.Do(func() {
		accountSwitchCached = clients.CLIVersionAtLeast(ctx, "Claude Code", runClaudeVersion, clients.ClaudeCodeVersionLine, minClaudeForAccountSwitch)
	})
	if !accountSwitchCached {
		return nil
	}
	return []string{"--allow-account-switch"}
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

	result, err := c.run(ctx, args, prompt, options, onLine)
	if err != nil {
		return "", err
	}
	log.Info("📋 Completed successfully - created new Claude session")
	return result, nil
}

// run gives the prompt to Claude Code as an argument, or through a stdin that stays open when messages may join
// the turn.
func (c *ClaudeClient) run(ctx context.Context, args []string, prompt string, options *clients.ClaudeOptions, onLine clients.ProgressCallback) (string, error) {
	steering := clients.SteeringFrom(ctx)
	steerable := steering != nil && claudeTakesSteering(ctx)
	var promptStdin io.Reader
	if steerable {
		args = append(args, "-p", "--input-format", "stream-json", "--replay-user-messages")
	}
	if !steerable {
		var promptArgs []string
		promptArgs, promptStdin = clients.ApplyPrompt(prompt)
		args = append(args, promptArgs...)
	}
	args = appendOptionArgs(args, options)
	args = append(args, clients.ClaudeSlackMCPArgs(ctx)...)

	log.Info("Claude command: %s", clients.ArgsForLog(args, prompt))

	timeout := options.RunTimeout()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := c.buildCommand(ctx, options, args)
	if promptStdin != nil {
		cmd.Stdin = promptStdin
	}

	log.Info("Running Claude command (timeout: %s, takes messages while it works: %t)", timeout, steerable)
	result, err := runClaude(ctx, cmd, prompt, steerable, steering, onLine)
	if err != nil {
		return "", agentcmd.WrapError(ctx, err, "Claude", timeout)
	}

	log.Info("Claude command completed successfully, outputLength: %d", len(result))
	return result, nil
}

func runClaude(
	ctx context.Context, cmd *exec.Cmd, prompt string, steerable bool, steering *clients.Steering, onLine clients.ProgressCallback,
) (string, error) {
	if !steerable {
		return clients.RunCommandStreaming(ctx, cmd, onLine)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", fmt.Errorf("failed to create stdin pipe: %w", err)
	}
	input := newSteerableInput(steering, stdin)
	defer input.close()
	return clients.RunCommandStreamingFrom(cmd, func() { input.start(prompt) }, func(line []byte) {
		input.watch(line)
		if onLine != nil {
			onLine(line)
		}
	})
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
	args = append(args, accountSwitchArgs(ctx)...)
	args = append(args,
		"--verbose",
		"--output-format", "stream-json",
		"--resume", sessionID,
		"-p",
	)

	result, err := c.run(ctx, args, prompt, options, onLine)
	if err != nil {
		return "", err
	}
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
	outboundDir := ""
	if options != nil {
		outboundDir = options.OutboundDir
	}
	if dirs := clients.ExtraDirs(outboundDir); len(dirs) > 0 && claudeTakesOutboundDir(ctx) {
		for _, dir := range dirs {
			args = append(args, "--add-dir", dir)
		}
	}
	allowed := clients.ClaudeSlackMCPAllowRule(ctx)
	if c.allowedTools != nil {
		allowed = append(c.allowedTools(), allowed...)
	}
	if len(allowed) > 0 {
		args = append(args, "--allowedTools", strings.Join(allowed, " "))
	}
	return args
}

// buildCommand creates the appropriate exec.Cmd with context based on options
func (c *ClaudeClient) buildCommand(ctx context.Context, options *clients.ClaudeOptions, args []string) *exec.Cmd {
	if options != nil && options.WorkDir != "" {
		log.Info("Using working directory: %s", options.WorkDir)
		return clients.BuildAgentCommandWithContextAndWorkDir(ctx, options.WorkDir, "claude", args...)
	}
	return clients.BuildAgentCommandWithContext(ctx, "claude", args...)
}
