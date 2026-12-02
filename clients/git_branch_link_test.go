package clients

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// withoutMachineGitConfig keeps settings like push.autoSetupRemote on the machine running the
// tests out of the results.
func withoutMachineGitConfig(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Ana")
	t.Setenv("GIT_AUTHOR_EMAIL", "ana@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Ana")
	t.Setenv("GIT_COMMITTER_EMAIL", "ana@example.com")
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func commitFile(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, dir, "add", name)
	mustGit(t, dir, "commit", "-q", "-m", "add "+name)
	return mustGit(t, dir, "rev-parse", "HEAD")
}

// commitOnOrigin pushes a new commit to branch on the clone's origin from a second clone, the way
// a person or GitHub would, and returns it.
func commitOnOrigin(t *testing.T, clone, branch, name string) string {
	t.Helper()
	other := t.TempDir()
	mustGit(t, "", "clone", "-q", mustGit(t, clone, "remote", "get-url", "origin"), other)
	if mustGit(t, other, "ls-remote", "--heads", "origin", branch) == "" {
		mustGit(t, other, "checkout", "-q", "-b", branch)
	} else {
		mustGit(t, other, "checkout", "-q", branch)
	}
	sha := commitFile(t, other, name)
	mustGit(t, other, "push", "-q", "origin", branch)
	return sha
}

func upstreamOf(t *testing.T, dir, branch string) string {
	t.Helper()
	return mustGit(t, dir, "for-each-ref", "--format=%(upstream:short)", "refs/heads/"+branch)
}

func isAncestor(dir, commit, of string) bool {
	cmd := exec.Command("git", "merge-base", "--is-ancestor", commit, of)
	cmd.Dir = dir
	return cmd.Run() == nil
}

func plainPushOutput(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("git", "push")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("plain git push succeeded, want it refused:\n%s", out)
	}
	return string(out)
}

func TestCreateWorktree_TheJobsBranchFollowsNoBranchAndAPlainPushNamesIt(t *testing.T) {
	withoutMachineGitConfig(t)
	clone, _, cleanup := setupTestGitRepoWithBareOrigin(t)
	defer cleanup()
	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return clone })

	worktree := filepath.Join(t.TempDir(), "job")
	if err := client.CreateWorktree(worktree, "nairid/job", "origin/main"); err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	if upstream := upstreamOf(t, worktree, "nairid/job"); upstream != "" {
		t.Errorf("new job branch follows %q, want no branch", upstream)
	}
	commitFile(t, worktree, "change.txt")
	hint := plainPushOutput(t, worktree)
	if !strings.Contains(hint, "--set-upstream origin nairid/job") || strings.Contains(hint, "HEAD:main") {
		t.Errorf("plain git push hint should name the job's branch and not main:\n%s", hint)
	}

	// The same branch made the way the old version made it gets the hint that pushes to main.
	old := filepath.Join(t.TempDir(), "old-job")
	mustGit(t, clone, "worktree", "add", "-q", old, "-b", "nairid/old-job", "origin/main")
	commitFile(t, old, "change.txt")
	if hint := plainPushOutput(t, old); !strings.Contains(hint, "HEAD:main") {
		t.Errorf("an old-style branch should get the hint that names main, got:\n%s", hint)
	}
}

func TestCreateBranch_ThePoolsBranchFollowsNoBranch(t *testing.T) {
	withoutMachineGitConfig(t)
	clone, _, cleanup := setupTestGitRepoWithBareOrigin(t)
	defer cleanup()
	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return clone })

	if err := client.CreateBranch("nairid/pool-ready-1", "origin/main"); err != nil {
		t.Fatalf("CreateBranch: %v", err)
	}
	if upstream := upstreamOf(t, clone, "nairid/pool-ready-1"); upstream != "" {
		t.Errorf("new pool branch follows %q, want no branch", upstream)
	}
}

func TestUnsetUpstreamIfInWorktree_ClearsOnlyTheLinkItIsGiven(t *testing.T) {
	withoutMachineGitConfig(t)
	clone, _, cleanup := setupTestGitRepoWithBareOrigin(t)
	defer cleanup()
	commitOnOrigin(t, clone, "feature", "feature.txt")
	mustGit(t, clone, "fetch", "-q", "origin")
	client := NewGitClient()

	mustGit(t, clone, "branch", "--track", "follows-main", "origin/main")
	mustGit(t, clone, "branch", "--track", "follows-feature", "origin/feature")
	mustGit(t, clone, "branch", "--no-track", "follows-none", "origin/main")

	cleared, err := client.UnsetUpstreamIfInWorktree(clone, "follows-main", "refs/remotes/origin/main")
	if err != nil || !cleared {
		t.Fatalf("UnsetUpstreamIfInWorktree(follows-main) = %v, %v; want true, nil", cleared, err)
	}
	if upstream := upstreamOf(t, clone, "follows-main"); upstream != "" {
		t.Errorf("follows-main still follows %q", upstream)
	}
	cleared, err = client.UnsetUpstreamIfInWorktree(clone, "follows-main", "refs/remotes/origin/main")
	if err != nil || cleared {
		t.Errorf("a second call = %v, %v; want false, nil", cleared, err)
	}
	cleared, err = client.UnsetUpstreamIfInWorktree(clone, "follows-none", "refs/remotes/origin/main")
	if err != nil || cleared {
		t.Errorf("a branch with no link = %v, %v; want false, nil", cleared, err)
	}
	cleared, err = client.UnsetUpstreamIfInWorktree(clone, "follows-feature", "refs/remotes/origin/main")
	if err != nil || cleared {
		t.Errorf("a branch with another link = %v, %v; want false, nil", cleared, err)
	}
	if upstream := upstreamOf(t, clone, "follows-feature"); upstream != "origin/feature" {
		t.Errorf("follows-feature follows %q, want origin/feature", upstream)
	}
}

func TestPullLatestInWorktree_ABranchWithNoLinkGetsWhatWasPushedToItAndNotMain(t *testing.T) {
	withoutMachineGitConfig(t)
	clone, _, cleanup := setupTestGitRepoWithBareOrigin(t)
	defer cleanup()
	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return clone })
	worktree := filepath.Join(t.TempDir(), "job")
	if err := client.CreateWorktree(worktree, "nairid/job", "origin/main"); err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	commitFile(t, worktree, "agent.txt")
	mustGit(t, worktree, "push", "-q", "origin", "nairid/job")
	pushedToBranch := commitOnOrigin(t, clone, "nairid/job", "review-fix.txt")
	pushedToMain := commitOnOrigin(t, clone, "main", "main.txt")

	if err := client.PullLatestInWorktree(worktree); err != nil {
		t.Fatalf("PullLatestInWorktree: %v", err)
	}
	if head := mustGit(t, worktree, "rev-parse", "HEAD"); head != pushedToBranch {
		t.Errorf("HEAD = %s, want the commit pushed to the job's branch %s", head, pushedToBranch)
	}
	if isAncestor(worktree, pushedToMain, "HEAD") {
		t.Error("the pull brought main into the job's branch")
	}
}

func TestPullLatestInWorktree_ANeverPushedBranchHasNothingToPull(t *testing.T) {
	withoutMachineGitConfig(t)
	clone, _, cleanup := setupTestGitRepoWithBareOrigin(t)
	defer cleanup()
	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return clone })
	worktree := filepath.Join(t.TempDir(), "job")
	if err := client.CreateWorktree(worktree, "nairid/job", "origin/main"); err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	before := mustGit(t, worktree, "rev-parse", "HEAD")
	commitOnOrigin(t, clone, "main", "main.txt")

	if err := client.PullLatestInWorktree(worktree); err != nil {
		t.Fatalf("PullLatestInWorktree: %v", err)
	}
	if head := mustGit(t, worktree, "rev-parse", "HEAD"); head != before {
		t.Errorf("HEAD moved from %s to %s", before, head)
	}
}

func TestPullLatestInWorktree_ABranchThatFollowsAnotherBranchPullsThatBranch(t *testing.T) {
	withoutMachineGitConfig(t)
	clone, _, cleanup := setupTestGitRepoWithBareOrigin(t)
	defer cleanup()
	commitOnOrigin(t, clone, "feature", "feature.txt")
	mustGit(t, clone, "fetch", "-q", "origin")
	worktree := filepath.Join(t.TempDir(), "job")
	mustGit(t, clone, "worktree", "add", "-q", "--track", "-b", "fix", worktree, "origin/feature")
	advanced := commitOnOrigin(t, clone, "feature", "feature-2.txt")

	if err := NewGitClient().PullLatestInWorktree(worktree); err != nil {
		t.Fatalf("PullLatestInWorktree: %v", err)
	}
	if head := mustGit(t, worktree, "rev-parse", "HEAD"); head != advanced {
		t.Errorf("HEAD = %s, want origin/feature's new commit %s", head, advanced)
	}
}

func TestPullLatest_TheRepositorysBranchWithNoLinkIsPulledByName(t *testing.T) {
	withoutMachineGitConfig(t)
	clone, _, cleanup := setupTestGitRepoWithBareOrigin(t)
	defer cleanup()
	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return clone })
	mustGit(t, clone, "checkout", "-q", "-b", "nairid/job")

	before := mustGit(t, clone, "rev-parse", "HEAD")
	commitOnOrigin(t, clone, "main", "main.txt")
	if err := client.PullLatest(); err != nil {
		t.Fatalf("PullLatest on a never-pushed branch: %v", err)
	}
	if head := mustGit(t, clone, "rev-parse", "HEAD"); head != before {
		t.Errorf("a never-pushed branch moved from %s to %s", before, head)
	}

	commitFile(t, clone, "agent.txt")
	mustGit(t, clone, "push", "-q", "origin", "nairid/job")
	pushed := commitOnOrigin(t, clone, "nairid/job", "review-fix.txt")
	if err := client.PullLatest(); err != nil {
		t.Fatalf("PullLatest: %v", err)
	}
	if head := mustGit(t, clone, "rev-parse", "HEAD"); head != pushed {
		t.Errorf("HEAD = %s, want the commit pushed to the branch %s", head, pushed)
	}
}

func TestFastForwardToOriginInWorktree(t *testing.T) {
	withoutMachineGitConfig(t)
	clone, _, cleanup := setupTestGitRepoWithBareOrigin(t)
	defer cleanup()
	client := NewGitClient()
	client.SetRepoPathProvider(func() string { return clone })
	newWorktree := func(name string) string {
		path := filepath.Join(t.TempDir(), name)
		if err := client.CreateWorktree(path, "nairid/"+name, "origin/main"); err != nil {
			t.Fatalf("CreateWorktree: %v", err)
		}
		return path
	}
	untouched, withCommit, blocked := newWorktree("untouched"), newWorktree("with-commit"), newWorktree("blocked")
	own := commitFile(t, withCommit, "agent.txt")
	if err := os.WriteFile(filepath.Join(blocked, "main.txt"), []byte("not the same"), 0o644); err != nil {
		t.Fatal(err)
	}
	blockedHead := mustGit(t, blocked, "rev-parse", "HEAD")
	newMain := commitOnOrigin(t, clone, "main", "main.txt")

	moved, err := client.FastForwardToOriginInWorktree(untouched, "main")
	if err != nil || !moved {
		t.Fatalf("untouched worktree: %v, %v; want true, nil", moved, err)
	}
	if head := mustGit(t, untouched, "rev-parse", "HEAD"); head != newMain {
		t.Errorf("untouched worktree HEAD = %s, want the newest main %s", head, newMain)
	}

	moved, err = client.FastForwardToOriginInWorktree(withCommit, "main")
	if err != nil || moved {
		t.Errorf("worktree with its own commit: %v, %v; want false, nil", moved, err)
	}
	if head := mustGit(t, withCommit, "rev-parse", "HEAD"); head != own {
		t.Errorf("worktree with its own commit moved to %s", head)
	}

	if _, err := client.FastForwardToOriginInWorktree(blocked, "main"); err == nil {
		t.Error("want an error when git refuses the fast-forward")
	}
	if head := mustGit(t, blocked, "rev-parse", "HEAD"); head != blockedHead {
		t.Errorf("refused worktree moved to %s", head)
	}
}

// withCustomerGitConfig stands in for a customer's own global git config.
func withCustomerGitConfig(t *testing.T, config string) {
	t.Helper()
	withoutMachineGitConfig(t)
	path := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(path, []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", path)
}

func TestCreateAndCheckoutBranch_APlainPushFromTheJobsBranchNeverMovesMain(t *testing.T) {
	for _, autoSetupMerge := range []string{"inherit", "always"} {
		for _, pushDefault := range []string{"upstream", "simple"} {
			t.Run(autoSetupMerge+"/"+pushDefault, func(t *testing.T) {
				withCustomerGitConfig(t, "[branch]\n\tautoSetupMerge = "+autoSetupMerge+"\n[push]\n\tdefault = "+pushDefault+"\n")
				clone, originGit, cleanup := setupTestGitRepoWithBareOrigin(t)
				defer cleanup()
				client := NewGitClient()
				client.SetRepoPathProvider(func() string { return clone })
				mainBefore, err := originGit("rev-parse", "main")
				if err != nil {
					t.Fatalf("rev-parse main on origin: %v\n%s", err, mainBefore)
				}

				if err := client.CreateAndCheckoutBranch("nairid/job"); err != nil {
					t.Fatalf("CreateAndCheckoutBranch: %v", err)
				}
				if upstream := upstreamOf(t, clone, "nairid/job"); upstream != "" {
					t.Errorf("new job branch follows %q, want no branch", upstream)
				}
				commitFile(t, clone, "agent.txt")
				push := exec.Command("git", "push")
				push.Dir = clone
				out, _ := push.CombinedOutput()
				if mainAfter, _ := originGit("rev-parse", "main"); mainAfter != mainBefore {
					t.Errorf("a plain git push from the job's branch moved main on origin:\n%s", out)
				}
			})
		}
	}
}

func TestPullLatestInWorktree_ABranchNameIsNeverReadAsAnOption(t *testing.T) {
	withoutMachineGitConfig(t)
	clone, _, cleanup := setupTestGitRepoWithBareOrigin(t)
	defer cleanup()
	ran := filepath.Join(t.TempDir(), "ran")
	uploadPack := filepath.Join(t.TempDir(), "upload-pack")
	if err := os.WriteFile(uploadPack, []byte("#!/bin/sh\ntouch "+ran+"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	branch := "--upload-pack=" + uploadPack
	mustGit(t, clone, "update-ref", "refs/heads/"+branch, "HEAD")
	mustGit(t, clone, "symbolic-ref", "HEAD", "refs/heads/"+branch)

	err := NewGitClient().PullLatestInWorktree(clone)
	if _, statErr := os.Stat(ran); statErr == nil {
		t.Fatal("git read the branch name as --upload-pack and ran it")
	}
	if err != nil {
		t.Errorf("a never-pushed branch should have nothing to pull: %v", err)
	}
}

func TestUnsetUpstreamIfInWorktree_ALocalBranchNamedLikeTheLinkDoesNotHideIt(t *testing.T) {
	withoutMachineGitConfig(t)
	clone, _, cleanup := setupTestGitRepoWithBareOrigin(t)
	defer cleanup()
	mustGit(t, clone, "branch", "origin/main")
	mustGit(t, clone, "branch", "--track", "nairid/job", "refs/remotes/origin/main")

	cleared, err := NewGitClient().UnsetUpstreamIfInWorktree(clone, "nairid/job", "refs/remotes/origin/main")
	if err != nil || !cleared {
		t.Fatalf("UnsetUpstreamIfInWorktree = %v, %v; want true, nil", cleared, err)
	}
	if upstream := mustGit(t, clone, "for-each-ref", "--format=%(upstream)", "refs/heads/nairid/job"); upstream != "" {
		t.Errorf("nairid/job still follows %q", upstream)
	}
}
