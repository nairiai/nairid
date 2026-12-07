//go:build !windows

package clients

import (
	"path/filepath"
	"strings"
	"testing"
)

// squashMergedAndPruned merges the job's branch into main on the remote as one new commit, deletes the branch
// there, and fetches with prune, as GitHub's "Squash and merge" with "Delete branch" and a later fetch leave a
// clone. It gives the branch's last commit, which GitHub keeps as the PR's.
func squashMergedAndPruned(t *testing.T, worktree string, git func(dir string, args ...string) string) string {
	t.Helper()
	last := git(worktree, "rev-parse", "HEAD")
	squash := git(worktree, "commit-tree", "-p", "origin/main", "-m", "Squashed PR #41", "HEAD^{tree}")
	git(worktree, "push", "-q", "origin", squash+":refs/heads/main")
	git(worktree, "push", "-q", "origin", "--delete", "nairid/job_1")
	git(worktree, "fetch", "-q", "--prune", "origin")
	return last
}

func TestWorkNotOnGitHub_CommitsInTheHistoryOfOneGitHubKeepsAreOnGitHub(t *testing.T) {
	for _, tc := range []struct {
		why    string
		kept   func(last string) []string
		change func(t *testing.T, worktree string, git func(dir string, args ...string) string)
		want   string
	}{
		{"none given", func(string) []string { return nil }, nil, CommitsNotOnGitHub},
		{"the PR's last commit", func(last string) []string { return []string{last} }, nil, ""},
		{"the PR's last commit, among others git does not have", func(last string) []string {
			return []string{strings.Repeat("ab", 20), last, strings.Repeat("cd", 32)}
		}, nil, ""},
		{"the PR's last commit, with a commit made since", func(last string) []string { return []string{last} },
			func(_ *testing.T, worktree string, git func(dir string, args ...string) string) {
				git(worktree, "commit", "-q", "--allow-empty", "-m", "not pushed")
			}, CommitsNotOnGitHub},
		{"the PR's last commit, with a file not committed", func(last string) []string { return []string{last} },
			func(t *testing.T, worktree string, _ func(dir string, args ...string) string) {
				writeTestFile(t, filepath.Join(worktree, "new.txt"))
			}, WorkNotCommitted},
		{"a commit git does not have", func(string) []string { return []string{strings.Repeat("ab", 20)} }, nil,
			CommitsNotOnGitHub},
		{"what is not a full commit id", func(last string) []string {
			return []string{last[:12], "--all", "HEAD", "refs/heads/nairid/job_1", "", last + "\n"}
		}, nil, CommitsNotOnGitHub},
	} {
		t.Run(tc.why, func(t *testing.T) {
			worktree, git := lookWorktree(t)
			git(worktree, "commit", "-q", "--allow-empty", "-m", "second")
			git(worktree, "push", "-q", "origin", "nairid/job_1")
			last := squashMergedAndPruned(t, worktree, git)
			if tc.change != nil {
				tc.change(t, worktree, git)
			}

			got, err := WorkNotOnGitHub(worktree, tc.kept(last)...)

			if err != nil || got != tc.want {
				t.Errorf("WorkNotOnGitHub = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestBranchNotOnOrigin(t *testing.T) {
	worktree, git := lookWorktree(t)
	if got, err := BranchNotOnOrigin(worktree); err != nil || got != "" {
		t.Errorf("with the branch on origin: %q, %v; want none", got, err)
	}

	git(worktree, "checkout", "-q", "-b", "nairid/other")
	if got, err := BranchNotOnOrigin(worktree); err != nil || got != "nairid/other" {
		t.Errorf("with a branch never pushed: %q, %v; want it", got, err)
	}

	git(worktree, "checkout", "-q", "nairid/job_1")
	squashMergedAndPruned(t, worktree, git)
	if got, err := BranchNotOnOrigin(worktree); err != nil || got != "nairid/job_1" {
		t.Errorf("with the branch deleted on origin: %q, %v; want it", got, err)
	}

	git(worktree, "push", "-q", "origin", "origin/main:refs/heads/nairid/job_1/later")
	git(worktree, "fetch", "-q", "origin")
	if got, err := BranchNotOnOrigin(worktree); err != nil || got != "nairid/job_1" {
		t.Errorf("with only a branch under its name on origin: %q, %v; want it", got, err)
	}

	git(worktree, "checkout", "-q", "--detach")
	if got, err := BranchNotOnOrigin(worktree); err == nil || got != "" {
		t.Errorf("on no branch: %q, %v; want an error", got, err)
	}
}
