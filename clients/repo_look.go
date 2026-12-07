package clients

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Why a repo folder holds work that is not on GitHub. They name no file, so they can go in a log.
const (
	WorkNotCommitted   = "has changes that are not committed"
	WorkHidden         = "has files that git status does not show, marked skip-worktree or assume-unchanged"
	WorkNotOnABranch   = "is not on a branch"
	WorkNoReflog       = "has no record of the commits it was on"
	CommitsNotOnGitHub = "has commits that are not on GitHub"
)

// RepoLookTimeout bounds each git command of a look. A var so tests can shorten it.
var RepoLookTimeout = time.Minute

// lookGitArgs keep the config of the folder looked at from running a command: no fsmonitor, no signature
// check, and no index write, so no post-index-change hook. Filters named in .gitattributes stay on: git has no
// switch for them.
var lookGitArgs = []string{
	"--no-pager", "--no-optional-locks",
	"-c", "core.fsmonitor=", "-c", "core.hooksPath=/dev/null", "-c", "core.untrackedCache=false",
	"-c", "log.showSignature=false",
}

// WorkNotOnGitHub looks at the worktree dir without asking GitHub. It returns "" when all its work is on
// GitHub: nothing uncommitted, untracked or hidden from git status, HEAD on a branch, and every commit in the
// worktree's own HEAD reflog, and the tip of every local branch that reflog moves from or to, in a
// remote-tracking ref of origin as last fetched, or in the history of a commit of keptByGitHub. Those are
// commits GitHub keeps after their branch is gone, like the last commit of a merged PR. One that is not a full
// commit id, or that git does not have, counts for nothing. Otherwise it says why. dir must have no link in its
// path.
func WorkNotOnGitHub(dir string, keptByGitHub ...string) (string, error) {
	out, err := lookGit(dir, nil, "rev-parse", "--show-toplevel", "--symbolic-full-name", "HEAD")
	if err != nil {
		return "", err
	}
	top, head, _ := strings.Cut(strings.TrimSuffix(out, "\n"), "\n")
	if filepath.Clean(filepath.FromSlash(top)) != dir {
		return "", errors.New("git looked at another folder")
	}
	status, err := lookGit(dir, nil, "status", "--porcelain", "-z", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return "", err
	}
	if status != "" {
		return WorkNotCommitted, nil
	}
	files, err := lookGit(dir, nil, "ls-files", "-v", "-z")
	if err != nil {
		return "", err
	}
	if hiddenFromStatus(files) {
		return WorkHidden, nil
	}
	if !strings.HasPrefix(head, "refs/heads/") {
		return WorkNotOnABranch, nil
	}
	reflog, err := lookGit(dir, nil, "log", "-g", "--format=%H%x09%gs", "HEAD", "--")
	if err != nil {
		return "", err
	}
	branchReflog, err := lookGit(dir, nil, "log", "-g", "--format=%H%x09%gs", head, "--")
	if err != nil {
		return "", err
	}
	// git walks the branch's reflog instead when HEAD's is missing or cannot be read.
	if reflog == "" || reflog == branchReflog {
		return WorkNoReflog, nil
	}
	commits, branches := []string{"HEAD"}, []string{}
	for _, line := range strings.Split(reflog, "\n") {
		commit, message, _ := strings.Cut(line, "\t")
		if commit == "" {
			continue
		}
		commits = append(commits, commit)
		for _, branch := range reflogBranches(message) {
			if branch != "" && !slices.Contains(branches, "refs/heads/"+branch) {
				branches = append(branches, "refs/heads/"+branch)
			}
		}
	}
	if len(branches) > 0 {
		tips, err := lookGit(dir, nil, append([]string{"for-each-ref", "--format=%(objectname)"}, branches...)...)
		if err != nil {
			return "", err
		}
		commits = append(commits, strings.Fields(tips)...)
	}
	countArgs := []string{"rev-list", "--count", "--stdin", "--not", "--remotes=origin"}
	for _, commit := range keptByGitHub {
		if isObjectName(commit) && hasCommit(dir, commit) {
			countArgs = append(countArgs, commit)
		}
	}
	count, err := lookGit(dir, strings.NewReader(strings.Join(commits, "\n")+"\n"), countArgs...)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(count) != "0" {
		return CommitsNotOnGitHub, nil
	}
	return "", nil
}

func hasCommit(dir, commit string) bool {
	_, err := lookGit(dir, nil, "cat-file", "-e", commit+"^{commit}")
	return err == nil
}

// BranchNotOnOrigin gives the branch HEAD of the worktree dir is on when origin, as last fetched, has no branch
// of that name: one deleted on GitHub after it was pushed, or one never pushed. It gives "" when origin has it.
// dir must have no link in its path.
func BranchNotOnOrigin(dir string) (string, error) {
	head, err := lookGit(dir, nil, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return "", err
	}
	branch, onABranch := strings.CutPrefix(strings.TrimSuffix(head, "\n"), "refs/heads/")
	if !onABranch || branch == "" {
		return "", errors.New("HEAD is on no branch")
	}
	remoteRef := "refs/remotes/origin/" + branch
	refs, err := lookGit(dir, nil, "for-each-ref", "--format=%(refname)", remoteRef)
	if err != nil {
		return "", err
	}
	if slices.Contains(strings.Split(refs, "\n"), remoteRef) {
		return "", nil
	}
	return branch, nil
}

// hiddenFromStatus: ls-files -v marks skip-worktree with S and assume-unchanged with a lower-case letter.
func hiddenFromStatus(files string) bool {
	for _, entry := range strings.Split(files, "\x00") {
		if entry != "" && (entry[0] == 'S' || entry[0] >= 'a' && entry[0] <= 'z') {
			return true
		}
	}
	return false
}

// reflogBranches names the local branches a HEAD reflog message moves from or to.
func reflogBranches(message string) []string {
	if moves, found := strings.CutPrefix(message, "checkout: moving from "); found {
		from, to, _ := strings.Cut(moves, " to ")
		return []string{from, to}
	}
	if _, branch, found := strings.Cut(message, "returning to refs/heads/"); found {
		return []string{branch}
	}
	return nil
}

// lookGit runs git in dir as the agent user and returns what it wrote to stdout. Nothing it can fetch is
// fetched.
func lookGit(dir string, stdin io.Reader, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), RepoLookTimeout)
	defer cancel()
	cmd := newRepoCommandContext(ctx, []string{"GIT_NO_LAZY_FETCH=1"}, "git", append(slices.Clone(lookGitArgs), args...)...)
	cmd.Dir = dir
	cmd.Stdin = stdin
	configureFetchProcessGroup(cmd, FetchOriginWaitDelay)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	err := cmd.Run()
	return stdout.String(), err
}
