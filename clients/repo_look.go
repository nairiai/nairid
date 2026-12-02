package clients

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Why a repo folder holds work that is not on GitHub. They name no file, so they can go in a log.
const (
	WorkNotCommitted   = "has changes that are not committed"
	WorkNotOnABranch   = "is not on a branch"
	BranchNotOnGitHub  = "is on a branch that is not on GitHub"
	CommitsNotOnGitHub = "has commits that are not on GitHub"
)

// RepoLookTimeout bounds each git command of a look. A var so tests can shorten it.
var RepoLookTimeout = time.Minute

// lookGitArgs keep the config of the folder looked at from running a command: no fsmonitor, and no index
// write, so no post-index-change hook. Filters named in .gitattributes stay on: git has no switch for them.
var lookGitArgs = []string{
	"--no-pager", "--no-optional-locks",
	"-c", "core.fsmonitor=", "-c", "core.hooksPath=/dev/null", "-c", "core.untrackedCache=false",
}

// WorkNotOnGitHub looks at the worktree dir without asking GitHub. It returns "" when all its work is on
// GitHub: nothing uncommitted or untracked, and no commit on its branch that is not in
// refs/remotes/origin/<branch> as last fetched. Otherwise it says why. dir must have no link in its path.
func WorkNotOnGitHub(dir string) (string, error) {
	out, err := lookGit(dir, "rev-parse", "--show-toplevel", "--symbolic-full-name", "HEAD")
	if err != nil {
		return "", err
	}
	top, head, _ := strings.Cut(strings.TrimSuffix(out, "\n"), "\n")
	if filepath.Clean(filepath.FromSlash(top)) != dir {
		return "", errors.New("git looked at another folder")
	}
	status, err := lookGit(dir, "status", "--porcelain", "-z", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return "", err
	}
	if status != "" {
		return WorkNotCommitted, nil
	}
	branch, onBranch := strings.CutPrefix(head, "refs/heads/")
	if !onBranch {
		return WorkNotOnABranch, nil
	}
	remote, err := lookGit(dir, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch+"^{commit}")
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && remote == "" {
		return BranchNotOnGitHub, nil
	}
	if err != nil {
		return "", err
	}
	count, err := lookGit(dir, "rev-list", "--count", "HEAD", "^"+strings.TrimSpace(remote))
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(count) != "0" {
		return CommitsNotOnGitHub, nil
	}
	return "", nil
}

// lookGit runs git in dir as the agent user and returns what it wrote to stdout. Nothing it can fetch is
// fetched.
func lookGit(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), RepoLookTimeout)
	defer cancel()
	cmd := newRepoCommandContext(ctx, []string{"GIT_NO_LAZY_FETCH=1"}, "git", append(slices.Clone(lookGitArgs), args...)...)
	cmd.Dir = dir
	configureFetchProcessGroup(cmd, FetchOriginWaitDelay)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	err := cmd.Run()
	return stdout.String(), err
}
