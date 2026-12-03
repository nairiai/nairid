package clients

import (
	"fmt"
	"maps"
	"slices"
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
	entries, err := headReflog(dir)
	if err != nil {
		return mark, err
	}
	mark.reflog = len(entries)
	mark.refs, err = refsIn(dir)
	return mark, err
}

// LookOnlyChanges is what a look-only turn did in its folder and, by git's own record, to origin.
type LookOnlyChanges struct {
	Committed    bool
	CommitBranch string   // the branch that holds the newest new commit, "" when none does
	Pushed       []string // the branches pushed to origin
}

// ChangesSince compares dir with mark, with git commands that only read. A new commit is one git made
// in the folder during the turn, by HEAD's record (see makesACommit); moving to commits made elsewhere,
// by a pull, a checkout or a reset, is not. A push is a ref of origin that git moved "by push" to a
// commit HEAD pointed to during the turn, or, for the branch the folder is on, to where it began.
func (g *GitClient) ChangesSince(dir string, mark FolderMark) (LookOnlyChanges, error) {
	var changes LookOnlyChanges
	entries, err := headReflog(dir)
	if err != nil {
		return changes, err
	}
	var made []string
	visited := map[string]bool{}
	for _, entry := range entries[:max(0, len(entries)-mark.reflog)] {
		visited[entry.commit] = true
		if makesACommit(entry.subject) {
			made = append(made, entry.commit)
		}
	}
	current, _ := currentBranchIn(dir)
	refs, err := refsIn(dir)
	if err != nil {
		return changes, err
	}
	for _, ref := range slices.Sorted(maps.Keys(refs)) {
		branch, onOrigin := strings.CutPrefix(ref, "refs/remotes/origin/")
		commit := refs[ref]
		if !onOrigin || branch == "HEAD" || commit == mark.refs[ref] {
			continue
		}
		if !visited[commit] && (branch != current || commit != mark.head) {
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

// makesACommit reports whether an entry of HEAD's record is git making a commit in the folder. Seen
// by run (git 2.50): "commit", "commit (amend)", "commit (merge)", "commit (cherry-pick)", "commit
// (initial)", "cherry-pick", "revert", "am", a rebase's "(pick)", "(reword)", "(squash)", "(fixup)" and
// "(continue)", also under "pull --rebase", and a merge or pull that is "Merge made by" a strategy.
// Not: "checkout", "reset", a merge or pull that is a "Fast-forward", and a rebase's "(start)",
// "(finish)", "(abort)" or "fast-forward". Anything else is not counted.
func makesACommit(subject string) bool {
	action, message, _ := strings.Cut(subject, ": ")
	if strings.HasPrefix(action, "commit") || action == "cherry-pick" || action == "revert" || action == "am" {
		return true
	}
	for _, step := range []string{"(pick)", "(reword)", "(squash)", "(fixup)", "(continue)"} {
		if strings.HasSuffix(action, step) {
			return true
		}
	}
	return strings.HasPrefix(message, "Merge made by")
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

// reflogEntry is one entry of HEAD's record: the commit HEAD moved to, and git's note of why.
type reflogEntry struct{ commit, subject string }

// headReflog is HEAD's record, newest first.
func headReflog(dir string) ([]reflogEntry, error) {
	out, err := repoGitOutput(dir, "reflog", "show", "--format=%H %gs", "HEAD", "--")
	if err != nil {
		return nil, fmt.Errorf("failed to read the record of HEAD in %s: %w", dir, err)
	}
	var entries []reflogEntry
	for _, line := range strings.Split(out, "\n") {
		if commit, subject, ok := strings.Cut(line, " "); ok || commit != "" {
			entries = append(entries, reflogEntry{commit, subject})
		}
	}
	return entries, nil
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
