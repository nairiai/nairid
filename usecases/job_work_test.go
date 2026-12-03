package usecases

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var bothSetups = []string{"one job at a time", "job folder"}

// save runs the safety net the way the handler does for the job's folder.
func (r *pushRuleRepo) save(dir string, released bool) (SavedWork, error) {
	r.t.Helper()
	worktree := ""
	if dir != r.repo {
		worktree = dir
	}
	return r.uc.SaveJobWork(worktree, r.job, SavedWorkCommitMessage, func() bool { return released })
}

func (r *pushRuleRepo) remoteBranches() string {
	return r.git(r.remote, "for-each-ref", "--format=%(refname)", "refs/heads/")
}

func TestSaveJobWork_NothingUnsavedPushesNothing(t *testing.T) {
	for _, setup := range bothSetups {
		t.Run(setup, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			branch, dir := r.jobDir(setup)
			before := r.remoteBranches()

			saved, err := r.save(dir, false)

			if err != nil || saved.Pushed || saved.Branch != branch {
				t.Fatalf("saved %+v, %v; want nothing pushed on %s", saved, err, branch)
			}
			if after := r.remoteBranches(); after != before {
				t.Errorf("remote branches changed from %q to %q", before, after)
			}
		})
	}
}

func TestSaveJobWork_FilesNotCommittedArePushedToTheJobsBranch(t *testing.T) {
	for _, setup := range bothSetups {
		t.Run(setup, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			branch, dir := r.jobDir(setup)
			r.write(dir, "fix.txt", "fix\n")

			saved, err := r.save(dir, false)

			if err != nil || !saved.Pushed || saved.Branch != branch {
				t.Fatalf("saved %+v, %v; want %s pushed", saved, err, branch)
			}
			if got := r.git(dir, "log", "-1", "--format=%s"); got != SavedWorkCommitMessage {
				t.Errorf("commit message %q, want %q", got, SavedWorkCommitMessage)
			}
			if head := r.git(dir, "rev-parse", "HEAD"); r.remoteRef(branch) != head || saved.CommitHash != head {
				t.Errorf("remote %s = %.7s, saved %.7s, want %.7s", branch, r.remoteRef(branch), saved.CommitHash, head)
			}
			if upstream := r.git(dir, "rev-parse", "--abbrev-ref", branch+"@{upstream}"); upstream != "origin/"+branch {
				t.Errorf("branch follows %q, want origin/%s", upstream, branch)
			}
			r.requireDefaultUntouched(r.base)
		})
	}
}

func TestSaveJobWork_CommitsTheAgentDidNotPushArePushed(t *testing.T) {
	for _, setup := range bothSetups {
		t.Run(setup, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			branch, dir := r.jobDir(setup)
			r.write(dir, "fix.txt", "fix\n")
			r.git(dir, "add", "fix.txt")
			r.git(dir, "commit", "-q", "-m", "fix: the login test")
			head := r.git(dir, "rev-parse", "HEAD")

			saved, err := r.save(dir, false)

			if err != nil || !saved.Pushed || r.remoteRef(branch) != head {
				t.Fatalf("saved %+v, %v; remote %s = %.7s, want the agent's commit %.7s", saved, err, branch, r.remoteRef(branch), head)
			}
			if got := r.git(dir, "rev-parse", "HEAD"); got != head {
				t.Errorf("nairid added a commit on top of the agent's: %.7s", got)
			}
		})
	}
}

func TestSaveJobWork_WorkOnTheDefaultBranchGoesToANewJobBranch(t *testing.T) {
	for _, setup := range bothSetups {
		t.Run(setup, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			branch, dir := r.jobDir(setup)
			if setup == "job folder" {
				r.git(dir, "checkout", "-q", "--detach")
				r.git(r.repo, "checkout", "-q", "--detach")
			}
			r.git(dir, "checkout", "-q", "main")
			r.write(dir, "fix.txt", "fix\n")
			r.git(dir, "add", "fix.txt")
			r.git(dir, "commit", "-q", "-m", "fix on main")
			r.write(dir, "more.txt", "more\n")

			saved, err := r.save(dir, false)

			if err != nil || !saved.Pushed {
				t.Fatalf("saved %+v, %v", saved, err)
			}
			r.requireWorkOnNewBranch(dir, saved.Branch, branch, "more.txt")
			r.requireDefaultUntouched(r.base)
		})
	}
}

func TestSaveJobWork_WorkOnNoBranchGoesToANewJobBranch(t *testing.T) {
	for _, setup := range bothSetups {
		t.Run(setup, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			branch, dir := r.jobDir(setup)
			r.git(dir, "checkout", "-q", "--detach")
			r.write(dir, "fix.txt", "fix\n")
			r.git(dir, "add", "fix.txt")
			r.git(dir, "commit", "-q", "-m", "fix on no branch")

			saved, err := r.save(dir, false)

			if err != nil || !saved.Pushed {
				t.Fatalf("saved %+v, %v", saved, err)
			}
			r.requireWorkOnNewBranch(dir, saved.Branch, branch, "fix.txt")
			r.requireDefaultUntouched(r.base)
		})
	}
}

func TestSaveJobWork_TheAgentsOwnBranchIsSavedUnderItsName(t *testing.T) {
	for _, setup := range bothSetups {
		t.Run(setup, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			_, dir := r.jobDir(setup)
			r.git(dir, "checkout", "-q", "-b", "fix/x")
			r.write(dir, "fix.txt", "fix\n")
			before := r.remoteBranches()

			saved, err := r.save(dir, false)

			if err != nil || !saved.Pushed || saved.Branch != "fix/x" {
				t.Fatalf("saved %+v, %v; want fix/x pushed", saved, err)
			}
			if head := r.git(dir, "rev-parse", "HEAD"); r.remoteRef("fix/x") != head {
				t.Errorf("remote fix/x = %.7s, want %.7s", r.remoteRef("fix/x"), head)
			}
			if after := r.remoteBranches(); after != before+"\nrefs/heads/fix/x" && after != "refs/heads/fix/x\n"+before {
				t.Errorf("remote branches are %q, want only fix/x added to %q", after, before)
			}
			r.requireDefaultUntouched(r.base)
		})
	}
}

func TestSaveJobWork_ARefusedPushKeepsTheCommitAndIsNeverForced(t *testing.T) {
	for _, setup := range bothSetups {
		t.Run(setup, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			branch, dir := r.jobDir(setup)
			r.git(r.seed, "checkout", "-q", "-b", branch)
			r.write(r.seed, "theirs.txt", "theirs\n")
			r.git(r.seed, "add", "theirs.txt")
			r.git(r.seed, "commit", "-q", "-m", "someone else")
			r.git(r.seed, "push", "-q", r.remote, branch)
			theirs := r.remoteRef(branch)
			r.write(dir, "fix.txt", "fix\n")

			saved, err := r.save(dir, false)

			if err == nil || saved.Pushed {
				t.Fatalf("saved %+v, %v; want the push refused", saved, err)
			}
			if r.remoteRef(branch) != theirs {
				t.Errorf("remote %s moved; a refused push must never be forced", branch)
			}
			if got := r.git(dir, "log", "-1", "--format=%s"); got != SavedWorkCommitMessage {
				t.Errorf("the commit is gone: last commit %q", got)
			}
			r.git(dir, "cat-file", "-e", "HEAD:fix.txt")
		})
	}
}

func TestSaveJobWork_AJobGivenToAnotherAgentIsNotPushed(t *testing.T) {
	for _, setup := range bothSetups {
		t.Run(setup, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			branch, dir := r.jobDir(setup)
			r.write(dir, "fix.txt", "fix\n")

			_, err := r.save(dir, true)

			if !errors.Is(err, ErrJobReleased) {
				t.Fatalf("err = %v, want ErrJobReleased", err)
			}
			if r.remoteRef(branch) != "" {
				t.Errorf("the work of a job given to another agent was pushed")
			}
		})
	}
}

func TestSaveJobWork_NoRepositoryDoesNothing(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	r.uc.appState.SetRepositoryContext(nil)
	r.write(r.repo, "fix.txt", "fix\n")
	before := r.remoteBranches()

	saved, err := r.uc.SaveJobWork("", "", SavedWorkCommitMessage, nil)

	if err != nil || saved.Pushed {
		t.Fatalf("saved %+v, %v", saved, err)
	}
	if after := r.remoteBranches(); after != before {
		t.Errorf("remote changed with no repository")
	}
	if status := r.git(r.repo, "status", "--porcelain"); !strings.Contains(status, "fix.txt") {
		t.Errorf("the file was touched: %q", status)
	}
}

func TestCleanupKeepsABranchWithCommitsThatAreNotOnGitHub(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	branch, dir := r.jobDir("job folder")
	r.write(dir, "fix.txt", "fix\n")
	r.git(dir, "add", "fix.txt")
	r.git(dir, "commit", "-q", "-m", "not pushed")

	if err := r.uc.CleanupJobWorktree(dir, branch); err != nil {
		t.Fatalf("CleanupJobWorktree: %v", err)
	}
	if err := r.uc.CleanupStaleBranches(); err != nil {
		t.Fatalf("CleanupStaleBranches: %v", err)
	}

	r.git(r.repo, "cat-file", "-e", "refs/heads/"+branch+":fix.txt")
}

func TestCleanupStillDeletesABranchThatIsOnGitHub(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	branch, dir := r.jobDir("job folder")
	r.write(dir, "fix.txt", "fix\n")
	if _, err := r.save(dir, false); err != nil {
		t.Fatal(err)
	}

	if err := r.uc.CleanupJobWorktree(dir, branch); err != nil {
		t.Fatalf("CleanupJobWorktree: %v", err)
	}

	if out := r.git(r.repo, "branch", "--list", branch); out != "" {
		t.Errorf("branch %s is on GitHub and should be gone locally, have %q", branch, out)
	}
}

// Set-aside work goes back only into a folder that holds nothing else, so a put-back never resets over
// a file that is already there.
func TestBringWorkBackLeavesFilesAlreadyInTheFolderAlone(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	_, dir := r.jobDir("one job at a time")
	if err := os.WriteFile(filepath.Join(dir, "job.txt"), []byte("the job's\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.uc.SetWorkAside(dir, "j1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "by-hand.txt"), []byte("a person's\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	stuck, err := r.uc.BringWorkBack(dir, "j1")

	if content, readErr := os.ReadFile(filepath.Join(dir, "by-hand.txt")); readErr != nil || string(content) != "a person's\n" {
		t.Errorf("the file already in the folder changed: %q, %v", content, readErr)
	}
	if err != nil || len(stuck) != 1 {
		t.Errorf("stuck %v, %v; want the job's work kept set aside", stuck, err)
	}
}

// A job given to another agent has nothing of its folder committed, not only nothing pushed.
func TestSaveJobWork_AReleasedJobsFilesAreNotCommitted(t *testing.T) {
	for _, setup := range bothSetups {
		t.Run(setup, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			_, dir := r.jobDir(setup)
			if err := os.WriteFile(filepath.Join(dir, "fix.txt"), []byte("fix\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			head := r.git(dir, "rev-parse", "HEAD")

			_, err := r.save(dir, true)

			if !errors.Is(err, ErrJobReleased) {
				t.Errorf("err %v, want ErrJobReleased", err)
			}
			if got := r.git(dir, "rev-parse", "HEAD"); got != head {
				t.Errorf("a commit was made for a released job")
			}
		})
	}
}

// A job given to another agent after its files were committed, right before the push: the commit
// stays in the folder and nothing is pushed.
func TestSaveJobWork_AJobGivenToAnotherAgentBeforeThePushIsNotPushed(t *testing.T) {
	for _, setup := range bothSetups {
		t.Run(setup, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			branch, dir := r.jobDir(setup)
			r.write(dir, "fix.txt", "fix\n")
			worktree := ""
			if dir != r.repo {
				worktree = dir
			}
			asked := 0
			releasedOnTheSecondAsk := func() bool {
				asked++
				return asked > 1
			}
			before := r.remoteBranches()

			saved, err := r.uc.SaveJobWork(worktree, branch, SavedWorkCommitMessage, releasedOnTheSecondAsk)

			if !errors.Is(err, ErrJobReleased) || saved.Pushed {
				t.Fatalf("saved %+v, err %v; want ErrJobReleased and nothing pushed", saved, err)
			}
			if after := r.remoteBranches(); after != before {
				t.Errorf("remote branches went from %q to %q for a job given to another agent", before, after)
			}
			if got := r.git(dir, "log", "-1", "--format=%s"); got != SavedWorkCommitMessage {
				t.Errorf("last commit %q, want the commit made before the job was given away", got)
			}
		})
	}
}

// Commits on the local default branch that are not on GitHub are kept under a ref of nairid's own
// before the branch is reset to origin's.
func TestCommitsOnTheLocalDefaultBranchAreKeptBeforeItIsReset(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	r.git(r.repo, "checkout", "-q", "main")
	if err := os.WriteFile(filepath.Join(r.repo, "m.txt"), []byte("on main only\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.git(r.repo, "add", "m.txt")
	r.git(r.repo, "commit", "-q", "-m", "not on GitHub")
	commit := r.git(r.repo, "rev-parse", "HEAD")

	if _, err := r.uc.resetAndPullDefaultBranch(); err != nil {
		t.Fatal(err)
	}

	if kept := r.git(r.repo, "for-each-ref", "--contains", commit, "--format=%(refname)", "refs/nairid/kept/"); kept == "" {
		t.Errorf("the commit is kept under no ref")
	}
}

// A default branch that matches origin's costs no git call to check.
func TestAResetOfACleanDefaultBranchRunsNoGitCallToKeepCommits(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	r.git(r.repo, "checkout", "-q", "main")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	wrapper := t.TempDir()
	calls := filepath.Join(wrapper, "calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + calls + "'\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(wrapper, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", wrapper+string(os.PathListSeparator)+os.Getenv("PATH"))

	if _, err := r.uc.resetAndPullDefaultBranch(); err != nil {
		t.Fatal(err)
	}

	logged, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range strings.Split(string(logged), "\n") {
		if strings.HasPrefix(call, "rev-list") || strings.HasPrefix(call, "update-ref") || strings.HasPrefix(call, "rev-parse --verify refs/heads/") {
			t.Errorf("git call to keep commits on a clean default branch: %q", call)
		}
	}
	if kept := r.git(r.repo, "for-each-ref", "refs/nairid/kept/"); kept != "" {
		t.Errorf("refs %q, want none", kept)
	}
}

// Two set-aside pieces of one job, the newer one does not go back cleanly: no piece is lost, every
// piece stays set aside, and the folder holds what it held before.
func TestBringWorkBackIsAllOrNothing(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	_, dir := r.jobDir("one job at a time")
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("f.txt", "piece one\n")
	write("unique1.txt", "only in piece one")
	if _, err := r.uc.SetWorkAside(dir, "j1"); err != nil {
		t.Fatal(err)
	}
	write("f.txt", "piece two\n")
	write("unique2.txt", "only in piece two")
	if _, err := r.uc.SetWorkAside(dir, "j1"); err != nil {
		t.Fatal(err)
	}

	stuck, err := r.uc.BringWorkBack(dir, "j1")

	if err != nil || len(stuck) != 2 {
		t.Fatalf("stuck %v, %v; want both pieces kept", stuck, err)
	}
	if left := r.git(dir, "for-each-ref", "--format=%(refname)", "refs/nairid/set-aside/j1/"); strings.Count(left, "\n") != 1 {
		t.Errorf("set-aside refs %q, want both", left)
	}
	if status := r.git(dir, "status", "--porcelain"); status != "" {
		t.Errorf("the folder holds %q, want what it held before", status)
	}
}

// A save whose time is already up leaves the folder as it is: nothing is committed, moved or pushed, and the
// work is reported as not saved, with its files still in the folder.
func TestSaveJobWorkWithin_NoTimeLeftLeavesTheWorkAsItIs(t *testing.T) {
	for _, setup := range bothSetups {
		t.Run(setup, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			branch, dir := r.jobDir(setup)
			r.write(dir, "fix.txt", "fix\n")
			before, head := r.remoteBranches(), r.git(dir, "rev-parse", "HEAD")
			worktree := ""
			if dir != r.repo {
				worktree = dir
			}
			ended, cancel := context.WithCancel(context.Background())
			cancel()

			saved, err := r.uc.SaveJobWorkWithin(ended, worktree, r.job, SavedWorkCommitMessage, nil)

			if err == nil || saved.Pushed || !saved.FilesLeft || saved.Branch != branch {
				t.Fatalf("saved %+v, %v; want the work left unsaved in the folder on %s", saved, err, branch)
			}
			if after := r.git(dir, "rev-parse", "HEAD"); after != head {
				t.Errorf("HEAD moved from %s to %s", head, after)
			}
			if after := r.remoteBranches(); after != before {
				t.Errorf("remote branches changed from %q to %q", before, after)
			}
			if _, err := os.Stat(filepath.Join(dir, "fix.txt")); err != nil {
				t.Errorf("the file is not in the folder: %v", err)
			}
		})
	}
}
