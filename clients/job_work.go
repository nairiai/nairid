package clients

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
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
	status, err := repoGitOutput(dir, "status", "--porcelain", "--ignore-submodules=dirty")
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

// keptBranchesLogged: a kept branch is logged once per process, not at every clean-up.
var keptBranchesLogged sync.Map

// BranchHasCommitsNotOnOrigin reports whether branch has commits that no remote-tracking branch of
// origin has. When git cannot tell, it says yes, so the branch is kept.
func (g *GitClient) BranchHasCommitsNotOnOrigin(branch string) bool {
	if branch == "" {
		return false
	}
	count, err := repoGitOutput(g.getRepoPath(), "rev-list", "--count", "refs/heads/"+branch, "--not", "--remotes=origin")
	return err != nil || count != "0"
}

// ExecInDir runs git in dir and gives its standard output.
func (g *GitClient) ExecInDir(dir string, args ...string) (string, error) {
	return repoGitOutput(dir, args...)
}

// DefaultBranchKnownLocally is origin's default branch as the clone last saw it, without asking origin.
func (g *GitClient) DefaultBranchKnownLocally(dir string) string {
	ref, err := repoGitOutput(dir, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(ref, "origin/")
}

// SetAsideRefs holds work nairid moved out of a folder, one ref per piece of work:
// refs/nairid/set-aside/<owner>/<time>. Agents do not see it in `git stash list`.
const SetAsideRefs = "refs/nairid/set-aside/"

// SetAsideIn moves the files dir has that are not committed, untracked ones too, out of the folder
// and under SetAsideRefs for owner. It reports false when there was nothing to move.
func (g *GitClient) SetAsideIn(dir, owner string) (bool, error) {
	stamp := strconv.FormatInt(time.Now().UnixNano(), 10)
	message := "nairid set-aside " + owner + " " + stamp
	cmd := newRepoCommand("git", "stash", "push", "--include-untracked", "--message", message)
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		return false, fmt.Errorf("git stash failed: %w\nOutput: %s", err, string(output))
	}
	commit, entry, err := stashEntryNamed(dir, message)
	if err != nil || commit == "" {
		return false, err
	}
	if _, err := repoGitOutput(dir, "update-ref", SetAsideRefs+owner+"/"+stamp, commit); err != nil {
		return true, fmt.Errorf("failed to keep the set-aside work of %s (it stays as %s in the stash): %w", owner, entry, err)
	}
	if _, err := repoGitOutput(dir, "stash", "drop", "--quiet", entry); err != nil {
		return true, fmt.Errorf("failed to drop %s from the stash: %w", entry, err)
	}
	return true, nil
}

// SetAsideWork is one piece of work kept under SetAsideRefs.
type SetAsideWork struct {
	Ref, Commit string
}

// SetAsideWorkOf lists the work kept for owner, oldest first.
func (g *GitClient) SetAsideWorkOf(dir, owner string) ([]SetAsideWork, error) {
	out, err := repoGitOutput(dir, "for-each-ref", "--sort=refname", "--format=%(refname) %(objectname)", SetAsideRefs+owner+"/")
	if err != nil {
		return nil, fmt.Errorf("failed to list the set-aside work of %s: %w", owner, err)
	}
	var found []SetAsideWork
	for _, line := range strings.Split(out, "\n") {
		if ref, commit, ok := strings.Cut(line, " "); ok {
			found = append(found, SetAsideWork{Ref: ref, Commit: commit})
		}
	}
	return found, nil
}

// PutBackIn applies set-aside work to dir and forgets it. When it does not go back cleanly, the
// folder is left as git left it and the work stays set aside.
func (g *GitClient) PutBackIn(dir string, work SetAsideWork) error {
	cmd := newRepoCommand("git", "stash", "apply", work.Commit)
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git stash apply failed: %w\nOutput: %s", err, string(output))
	}
	if _, err := repoGitOutput(dir, "update-ref", "-d", work.Ref, work.Commit); err != nil {
		return fmt.Errorf("failed to forget %s after putting it back: %w", work.Ref, err)
	}
	return nil
}

// ForgetSetAside drops a ref of set-aside work once its work is safe elsewhere.
func (g *GitClient) ForgetSetAside(dir string, work SetAsideWork) error {
	_, err := repoGitOutput(dir, "update-ref", "-d", work.Ref, work.Commit)
	return err
}

// stashEntryNamed gives the commit and the entry of the newest stash entry whose message is message.
// Entries are found by name, never by number, because every folder of a repository shares the list.
func stashEntryNamed(dir, message string) (commit, entry string, err error) {
	out, err := repoGitOutput(dir, "stash", "list", "--format=%H%x00%gd%x00%gs")
	if err != nil {
		return "", "", fmt.Errorf("git stash list failed: %w", err)
	}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Split(line, "\x00")
		if len(fields) == 3 && (fields[2] == message || strings.HasSuffix(fields[2], ": "+message)) {
			return fields[0], fields[1], nil
		}
	}
	return "", "", nil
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
