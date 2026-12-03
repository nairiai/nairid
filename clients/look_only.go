package clients

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// FolderMark is where a folder stood before a look-only turn.
type FolderMark struct {
	At     time.Time
	head   string
	reflog int               // entries in HEAD's reflog
	refs   map[string]string // refs/heads/* and refs/remotes/* to their commits
}

// MarkFolder notes where dir stands. It runs git commands that only read, and none that reach origin.
func (g *GitClient) MarkFolder(dir string) (FolderMark, error) {
	mark := FolderMark{At: time.Now()}
	mark.head, _ = repoGitOutput(dir, "rev-parse", "--verify", "--quiet", "HEAD")
	visited, err := headReflog(dir)
	if err != nil {
		return mark, err
	}
	mark.reflog = len(visited)
	mark.refs, err = refsIn(dir)
	return mark, err
}

// LookOnlyChanges is what a look-only turn did in its folder and, by git's own record, to origin.
type LookOnlyChanges struct {
	Committed    bool
	CommitBranch string   // the branch that holds the newest new commit, "" when none does
	Pushed       []string // the branches pushed to origin
}

// ChangesSince compares dir with mark, with git commands that only read. A new commit is one HEAD
// pointed to during the turn that is newer than the mark and on no ref the mark saw, so a branch
// fetched and checked out is not one. A push is a ref of origin that git moved "by push" to a commit
// this folder made or stood on during the turn.
func (g *GitClient) ChangesSince(dir string, mark FolderMark) (LookOnlyChanges, error) {
	var changes LookOnlyChanges
	visited, err := headReflog(dir)
	if err != nil {
		return changes, err
	}
	visited = visited[:max(0, len(visited)-mark.reflog)]
	made, err := commitsMadeSince(dir, mark, visited)
	if err != nil {
		return changes, err
	}
	ours := map[string]bool{mark.head: true}
	for _, commit := range slices.Concat(visited, made) {
		ours[commit] = true
	}
	if head, err := repoGitOutput(dir, "rev-parse", "--verify", "--quiet", "HEAD"); err == nil {
		ours[head] = true
	}
	refs, err := refsIn(dir)
	if err != nil {
		return changes, err
	}
	for _, ref := range slices.Sorted(maps.Keys(refs)) {
		branch, onOrigin := strings.CutPrefix(ref, "refs/remotes/origin/")
		if !onOrigin || branch == "HEAD" || refs[ref] == mark.refs[ref] || !ours[refs[ref]] {
			continue
		}
		if how, err := repoGitOutput(dir, "reflog", "show", "-n", "1", "--format=%gs", ref, "--"); err == nil && how == "update by push" {
			changes.Pushed = append(changes.Pushed, branch)
		}
	}
	if len(made) > 0 {
		changes.Committed = true
		changes.CommitBranch = branchHolding(dir, made[0])
	}
	return changes, nil
}

// PushedEarlier reports whether git's record of origin's branch shows a push from this clone.
func (g *GitClient) PushedEarlier(dir, branch string) bool {
	record, err := repoGitOutput(dir, "reflog", "show", "--format=%gs", "refs/remotes/origin/"+branch, "--")
	return err == nil && slices.Contains(strings.Split(record, "\n"), "update by push")
}

// CurrentBranchIn is the branch dir is on, "" when it is on none.
func (g *GitClient) CurrentBranchIn(dir string) string {
	branch, _ := currentBranchIn(dir)
	return branch
}

func headReflog(dir string) ([]string, error) {
	out, err := repoGitOutput(dir, "reflog", "show", "--format=%H", "HEAD", "--")
	if err != nil {
		return nil, fmt.Errorf("failed to read the record of HEAD in %s: %w", dir, err)
	}
	return strings.Fields(out), nil
}

func refsIn(dir string) (map[string]string, error) {
	out, err := repoGitOutput(dir, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/", "refs/remotes/")
	if err != nil {
		return nil, fmt.Errorf("failed to read the refs of %s: %w", dir, err)
	}
	refs := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if ref, commit, ok := strings.Cut(line, " "); ok {
			refs[ref] = commit
		}
	}
	return refs, nil
}

// commitsMadeSince lists, newest first, the commits among visited and their parents that are newer
// than the mark and on no ref the mark saw.
func commitsMadeSince(dir string, mark FolderMark, visited []string) ([]string, error) {
	if len(visited) == 0 {
		return nil, nil
	}
	var revs strings.Builder
	for _, commit := range visited {
		revs.WriteString(commit + "\n")
	}
	for _, commit := range mark.refs {
		revs.WriteString("^" + commit + "\n")
	}
	if mark.head != "" {
		revs.WriteString("^" + mark.head + "\n")
	}
	cmd := newRepoCommand("git", "rev-list", "--stdin", "--max-age="+strconv.FormatInt(mark.At.Unix(), 10))
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(revs.String())
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to list the new commits of %s: %w", dir, err)
	}
	return strings.Fields(string(out)), nil
}

// branchHolding is the branch dir is on when it holds commit, or else the first branch that does.
func branchHolding(dir, commit string) string {
	out, err := repoGitOutput(dir, "for-each-ref", "--contains", commit, "--format=%(refname)", "refs/heads/")
	if err != nil {
		return ""
	}
	var branches []string
	for _, ref := range strings.Fields(out) {
		branches = append(branches, strings.TrimPrefix(ref, "refs/heads/"))
	}
	if current, _ := currentBranchIn(dir); current != "" && slices.Contains(branches, current) {
		return current
	}
	if len(branches) > 0 {
		return branches[0]
	}
	return ""
}
