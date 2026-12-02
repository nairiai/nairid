package clients

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// FolderWork is what a job folder holds that is not on GitHub.
type FolderWork struct {
	Branch   string // "" when the folder is on no branch
	Dirty    bool   // files that are not committed
	Unpushed bool   // commits that no branch on origin has
}

func (w FolderWork) Unsaved() bool { return w.Dirty || w.Unpushed }

// FolderWorkIn reads, from git's standard output only, which branch dir is on and what of its work
// is not on GitHub. A commit counts as on GitHub when a remote-tracking branch of origin has it.
func (g *GitClient) FolderWorkIn(dir string) (FolderWork, error) {
	var work FolderWork
	branch, err := repoGitOutput(dir, "branch", "--show-current")
	if err != nil {
		return work, fmt.Errorf("failed to read the branch of %s: %w", dir, err)
	}
	work.Branch = branch
	status, err := repoGitOutput(dir, "status", "--porcelain")
	if err != nil {
		return work, fmt.Errorf("failed to read the status of %s: %w", dir, err)
	}
	work.Dirty = status != ""
	count, err := repoGitOutput(dir, "rev-list", "--count", "HEAD", "--not", "--remotes=origin")
	if err != nil {
		return work, fmt.Errorf("failed to count the commits of %s that are not on origin: %w", dir, err)
	}
	work.Unpushed = count != "0"
	return work, nil
}

// ErrBranchNotOnGitHub: the branch was not deleted because it has commits that are not on GitHub.
var ErrBranchNotOnGitHub = errors.New("the branch has commits that are not on GitHub")

// BranchHasCommitsNotOnOrigin reports whether branch has commits that no remote-tracking branch of
// origin has. When git cannot tell, it says yes, so the branch is kept.
func (g *GitClient) BranchHasCommitsNotOnOrigin(branch string) bool {
	if branch == "" {
		return false
	}
	count, err := repoGitOutput(g.getRepoPath(), "rev-list", "--count", "refs/heads/"+branch, "--not", "--remotes=origin")
	return err != nil || count != "0"
}

// StashWorkIn sets aside the files dir has that are not committed, untracked ones too, under message.
func (g *GitClient) StashWorkIn(dir, message string) error {
	cmd := newRepoCommand("git", "stash", "push", "--include-untracked", "--message", message)
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git stash failed: %w\nOutput: %s", err, string(output))
	}
	return nil
}

// RestoreStashIn puts the newest stash entry named message back into dir and drops it. It returns
// false when there is none. An entry that does not go back cleanly stays on the stash, and the folder
// is left as git left it. Entries are found by their name and their commit, never by their number,
// because every folder of a repository shares one stash list.
func (g *GitClient) RestoreStashIn(dir, message string) (bool, error) {
	commit, err := stashCommitNamed(dir, message)
	if err != nil || commit == "" {
		return false, err
	}
	cmd := newRepoCommand("git", "stash", "apply", commit)
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		return true, fmt.Errorf("git stash apply failed: %w\nOutput: %s", err, string(output))
	}
	entry, err := stashEntryOfCommit(dir, commit)
	if err != nil || entry == "" {
		return true, err
	}
	drop := newRepoCommand("git", "stash", "drop", "--quiet", entry)
	drop.Dir = dir
	if output, err := drop.CombinedOutput(); err != nil {
		return true, fmt.Errorf("git stash drop failed: %w\nOutput: %s", err, string(output))
	}
	return true, nil
}

func stashEntries(dir string) ([][]string, error) {
	out, err := repoGitOutput(dir, "stash", "list", "--format=%H%x00%gd%x00%gs")
	if err != nil {
		return nil, fmt.Errorf("git stash list failed: %w", err)
	}
	var entries [][]string
	for _, line := range strings.Split(out, "\n") {
		if fields := strings.Split(line, "\x00"); len(fields) == 3 {
			entries = append(entries, fields)
		}
	}
	return entries, nil
}

// stashCommitNamed gives the commit of the newest stash entry whose message is message.
func stashCommitNamed(dir, message string) (string, error) {
	entries, err := stashEntries(dir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if subject := entry[2]; subject == message || strings.HasSuffix(subject, ": "+message) {
			return entry[0], nil
		}
	}
	return "", nil
}

func stashEntryOfCommit(dir, commit string) (string, error) {
	entries, err := stashEntries(dir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry[0] == commit {
			return entry[1], nil
		}
	}
	return "", nil
}

// OpenPullRequest is an open PR of a branch, as GitHub reports it.
type OpenPullRequest struct {
	Number            int       `json:"number"`
	URL               string    `json:"url"`
	CreatedAt         time.Time `json:"createdAt"`
	IsCrossRepository bool      `json:"isCrossRepository"`
}

// OpenPullRequestOfBranch asks GitHub once for the open PR whose head is branch in this repository.
// A PR from a fork with a branch of the same name is not this repository's. It returns nil when there
// is none.
func (g *GitClient) OpenPullRequestOfBranch(dir, branch string) (*OpenPullRequest, error) {
	cmd := newRepoCommand("gh", "pr", "list", "--head="+branch, "--state=open", "--json=number,url,createdAt,isCrossRepository")
	cmd.Dir = dir
	output, err := g.executeWithRetryInDir(cmd, dir, "look up the open PR of the job's branch")
	if err != nil {
		return nil, fmt.Errorf("failed to look up the open PR of %s: %w\nOutput: %s", branch, err, RedactURLCredentials(string(output)))
	}
	start := bytes.IndexByte(output, '[')
	if start < 0 {
		return nil, fmt.Errorf("failed to read the open PR of %s: no list in gh's answer", branch)
	}
	var pullRequests []OpenPullRequest
	if err := json.NewDecoder(bytes.NewReader(output[start:])).Decode(&pullRequests); err != nil {
		return nil, fmt.Errorf("failed to read the open PR of %s: %w", branch, err)
	}
	for _, pullRequest := range pullRequests {
		if !pullRequest.IsCrossRepository && pullRequest.Number > 0 {
			found := pullRequest
			return &found, nil
		}
	}
	return nil, nil
}

func (p *OpenPullRequest) ID() string { return strconv.Itoa(p.Number) }
