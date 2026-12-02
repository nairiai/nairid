package clients

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// HooksPathSetting reads core.hooksPath the way git does when it runs a hook: from the repo, the user,
// the machine and the environment.
func (g *GitClient) HooksPathSetting() (value string, isSet bool, err error) {
	cmd := newRepoCommand("git", "config", "--get", "core.hooksPath")
	g.setWorkDir(cmd)
	output, err := cmd.Output()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("git config --get core.hooksPath: %w\nOutput: %s", err, stderrOf(err))
	}
	return strings.TrimSpace(string(output)), true, nil
}

// HooksDir is the folder git runs the repo's hooks from, as git prints it.
func (g *GitClient) HooksDir() (string, error) {
	cmd := newRepoCommand("git", "rev-parse", "--git-path", "hooks")
	g.setWorkDir(cmd)
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git rev-parse --git-path hooks: %w\nOutput: %s", err, stderrOf(err))
	}
	return strings.TrimSpace(string(output)), nil
}

func stderrOf(err error) string {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return string(exitErr.Stderr)
	}
	return ""
}
