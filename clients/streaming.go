package clients

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// CommandError wraps a command execution error with its captured output.
// Client packages convert this to core.ErrClaudeCommandErr.
type CommandError struct {
	Err    error
	Output string
}

func (e *CommandError) Error() string {
	return e.Err.Error()
}

func (e *CommandError) Unwrap() error {
	return e.Err
}

// RunCommandStreaming executes a command, reading stdout line-by-line and calling onLine
// for each non-empty line. It accumulates the full output and returns it on success.
// This replaces cmd.CombinedOutput() to enable real-time progress streaming.
func RunCommandStreaming(ctx context.Context, cmd *exec.Cmd, onLine ProgressCallback) (string, error) {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("failed to create stdout pipe: %w", err)
	}
	cmd.Stderr = cmd.Stdout
	return stream(cmd, stdout, nil, onLine)
}

// RunCommandStreamingFrom is RunCommandStreaming for a command that is spoken to while it runs: onStart is
// called once the command has started, and must not block. onLine gets stdout only, since a diagnostic in the
// middle of a line would lose what the command said. The output ends with what it wrote to stderr.
func RunCommandStreamingFrom(cmd *exec.Cmd, onStart func(), onLine ProgressCallback) (string, error) {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("failed to create stdout pipe: %w", err)
	}
	var diagnostics bytes.Buffer
	cmd.Stderr = &diagnostics
	output, err := stream(cmd, stdout, onStart, onLine)
	said := strings.TrimSpace(diagnostics.String())
	if said == "" {
		return output, err
	}
	var commandErr *CommandError
	if errors.As(err, &commandErr) {
		commandErr.Output += "\n" + said
		return "", err
	}
	if err != nil {
		return "", err
	}
	return output + "\n" + said, nil
}

func stream(cmd *exec.Cmd, stdout io.Reader, onStart func(), onLine ProgressCallback) (string, error) {
	finish, err := startAgentProcess(cmd)
	if err != nil {
		return "", fmt.Errorf("failed to start command: %w", err)
	}
	if onStart != nil {
		onStart()
	}

	var fullOutput strings.Builder
	reader := bufio.NewReader(stdout)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			fullOutput.Write(line)
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 && onLine != nil {
				onLine(trimmed)
			}
		}
		if err != nil {
			break
		}
	}

	waitErr := cmd.Wait()
	if errors.Is(waitErr, exec.ErrWaitDelay) {
		// The command succeeded; only something it left running still holds its stderr.
		waitErr = nil
	}
	if err := finish(waitErr); err != nil {
		return "", &CommandError{
			Err:    err,
			Output: fullOutput.String(),
		}
	}

	return strings.TrimSpace(fullOutput.String()), nil
}
