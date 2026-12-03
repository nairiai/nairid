package codex

import (
	"context"
	"errors"
	"sync"
	"time"

	"nairid/clients"
	"nairid/core"
	"nairid/core/log"
)

// -c rather than --disable: Codex ignores an unknown features.<x> key but errors on --disable <x>.
var personalToolSourceOverrides = []string{"-c", "features.apps=false", "-c", "features.plugins=false"}

// minCodexForOutboundDir is the first Codex that may be given the job's outbound folder. exec knows --add-dir
// from 0.59.0, and from 0.149.0 the macOS sandbox keeps an added folder in place and refuses one that is a link.
var minCodexForOutboundDir = [3]int{0, 149, 0}

var (
	outboundDirOnce   sync.Once
	outboundDirCached bool

	// runCodexVersion is a package var so tests can stub the version probe.
	runCodexVersion = clients.CLIVersionProbe("codex")
)

// codexTakesOutboundDir reports, once per process, whether the installed Codex may be given the job's outbound
// folder. If its version can't be read, the folder is left out and the command stays as it was before.
func codexTakesOutboundDir(ctx context.Context) bool {
	outboundDirOnce.Do(func() {
		outboundDirCached = clients.CLIVersionAtLeast(ctx, "Codex", runCodexVersion, clients.CodexVersionLine, minCodexForOutboundDir)
		if !outboundDirCached {
			log.Info("Codex is older than 0.149.0 or its version is unknown; the job's outbound folder is not passed to it")
		}
	})
	return outboundDirCached
}

type CodexClient struct {
	permissionMode string
	workDir        string
}

func NewCodexClient(permissionMode, workDir string) *CodexClient {
	return &CodexClient{
		permissionMode: permissionMode,
		workDir:        workDir,
	}
}

func (c *CodexClient) StartNewSession(ctx context.Context, prompt string, options *clients.CodexOptions, onLine clients.ProgressCallback) (string, error) {
	log.Info("📋 Starting to create new Codex session")

	args := c.buildBaseArgs(ctx, options)
	args = append(args, prompt)

	log.Info("Codex command: %s", clients.ArgsForLog(args, prompt))

	timeout := options.RunTimeout()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := clients.BuildAgentCommandWithContextAndWorkDir(ctx, c.folder(options), "codex", args...)

	log.Info("Running Codex command (timeout: %s)", timeout)
	result, err := clients.RunCommandStreaming(ctx, cmd, onLine)
	if err != nil {
		return "", handleCommandError(ctx, err, "Codex", timeout)
	}

	log.Info("Codex command completed successfully, outputLength: %d", len(result))
	log.Info("📋 Completed successfully - created new Codex session")
	return result, nil
}

func (c *CodexClient) ContinueSession(ctx context.Context, threadID, prompt string, options *clients.CodexOptions, onLine clients.ProgressCallback) (string, error) {
	log.Info("📋 Starting to continue Codex session: %s", threadID)

	// Command structure: codex [GLOBAL_OPTIONS] exec [EXEC_OPTIONS] resume [SESSION_ID] [PROMPT]
	args := c.buildBaseArgs(ctx, options)

	// RESUME SUBCOMMAND with session ID and prompt
	args = append(args, "resume", threadID, prompt)

	log.Info("Codex command: %s", clients.ArgsForLog(args, prompt))

	timeout := options.RunTimeout()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := clients.BuildAgentCommandWithContextAndWorkDir(ctx, c.folder(options), "codex", args...)

	log.Info("Running Codex command (timeout: %s)", timeout)
	result, err := clients.RunCommandStreaming(ctx, cmd, onLine)
	if err != nil {
		return "", handleCommandError(ctx, err, "Codex", timeout)
	}

	log.Info("Codex command completed successfully, outputLength: %d", len(result))
	log.Info("📋 Completed successfully - continued Codex session")
	return result, nil
}

// folder is the job's folder, or the one the client was made with when the call names none.
func (c *CodexClient) folder(options *clients.CodexOptions) string {
	if options != nil && options.WorkDir != "" {
		return options.WorkDir
	}
	return c.workDir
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

// buildBaseArgs constructs the base command arguments for Codex sessions (both new and resume)
// Command structure: codex [GLOBAL_OPTIONS] exec [EXEC_OPTIONS]
func (c *CodexClient) buildBaseArgs(ctx context.Context, options *clients.CodexOptions) []string {
	var args []string

	// GLOBAL OPTIONS (before 'exec' subcommand)

	if folder := c.folder(options); folder != "" {
		args = append(args, "-C", folder)
	}

	// Model selection
	if options != nil && options.Model != "" {
		args = append(args, "-m", options.Model)
	}
	if options != nil && options.Effort != "" {
		args = append(args, "-c", "model_reasoning_effort="+options.Effort)
	}

	// A ChatGPT login otherwise adds the user's connected apps (codex_apps) and account plugins
	// (e.g. codex-security) as tools; the agent must only see the MCP servers nairid configured.
	args = append(args, personalToolSourceOverrides...)

	// Web search - always enabled
	args = append(args, "--search")

	// EXEC SUBCOMMAND
	args = append(args, "exec")

	// EXEC OPTIONS (after 'exec' subcommand)

	// Permission mode - map nairid modes to Codex flags
	if c.permissionMode == "bypassPermissions" {
		// Completely unrestricted access (no sandbox, no approvals)
		args = append(args, "--dangerously-bypass-approvals-and-sandbox")
	} else {
		// Default: workspace writes allowed
		if options != nil && options.Sandbox != "" {
			// Use custom sandbox mode if provided
			args = append(args, "--sandbox", options.Sandbox)
		} else {
			// Default sandbox mode
			args = append(args, "--sandbox", "workspace-write")
		}
		if options != nil && options.OutboundDir != "" && codexTakesOutboundDir(ctx) {
			args = append(args, "--add-dir", options.OutboundDir)
		}
	}

	args = append(args, "--json", "--skip-git-repo-check")

	return args
}
