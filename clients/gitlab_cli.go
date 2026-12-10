package clients

import (
	"context"
	"fmt"
	"strings"
	"time"

	"nairid/core/log"
)

// GitLabCLITimeout bounds each glab call of the start check. A var so tests can shorten it.
var GitLabCLITimeout = 30 * time.Second

// CheckGitLabCLI says why the GitLab CLI cannot be used for a repo on host, nil when it can: glab must be
// installed and logged in to host. It changes nothing.
func (g *GitClient) CheckGitLabCLI(host string) error {
	log.Info("📋 Starting to check GitLab CLI availability for %s", host)
	if output, err := g.runGitLabCLI("--version"); err != nil {
		return fmt.Errorf("the GitLab CLI (glab) is not installed: %w\nOutput: %s", err, output)
	}
	if output, err := g.runGitLabCLI("auth", "status", "--hostname", host); err != nil {
		return fmt.Errorf("the GitLab CLI (glab) is not logged in to %s (run 'glab auth login --hostname %s'): %w\nOutput: %s",
			host, host, err, output)
	}
	log.Info("✅ GitLab CLI is available and logged in to %s", host)
	return nil
}

func (g *GitClient) runGitLabCLI(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), GitLabCLITimeout)
	defer cancel()
	cmd := newRepoCommandContext(ctx, nil, "glab", args...)
	g.setWorkDir(cmd)
	// sudo can't pass a SIGKILL on, so the timeout kills the whole group, as for fetch.
	configureFetchProcessGroup(cmd, FetchOriginWaitDelay)
	output, err := cmd.CombinedOutput()
	return RedactURLCredentials(strings.TrimSpace(string(output))), err
}
