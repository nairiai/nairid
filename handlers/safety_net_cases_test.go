package handlers

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nairid/models"
)

const refuseCommitWhileMarked = "#!/bin/sh\n[ -f \"$(git rev-parse --git-common-dir)/refuse-commit\" ] && { echo 'error: commits are closed'; exit 1; }\nexit 0\n"

func gitSucceeds(dir string, args ...string) bool {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	return cmd.Run() == nil
}

// remoteBranchesWith lists the branches on GitHub that hold file.
func remoteBranchesWith(r *safetyNetRepo, file string) []string {
	var found []string
	for _, branch := range strings.Fields(r.git(r.remote, "for-each-ref", "--format=%(refname:short)", "refs/heads")) {
		if gitSucceeds(r.remote, "cat-file", "-e", branch+":"+file) {
			found = append(found, branch)
		}
	}
	return found
}

func setAsideRefsOf(r *safetyNetRepo, owner string) string {
	return r.git(r.repo, "for-each-ref", "--format=%(refname)", "refs/nairid/set-aside/"+owner+"/")
}

func refuseCommitsWhileMarked(t *testing.T, r *safetyNetRepo) (marker string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.repo, ".git", "hooks", "pre-commit"), []byte(refuseCommitWhileMarked), 0o755); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(r.repo, ".git", "refuse-commit")
}

func mark(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeText(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// After a crash or a restart during a turn, with one job at a time, the job whose turn it was still owns
// what is in the shared clone, whatever branch the agent left it on. Its commits and files end on GitHub.
func TestWorkOfATurnThatNeverEndedIsSavedForItsJob(t *testing.T) {
	cases := []struct {
		name string
		act  func(r *safetyNetRepo, dir string)
		file string
	}{
		{"on the job's branch, a commit and a file", func(r *safetyNetRepo, dir string) {
			commitIn(t, r.git, "k.txt")(dir)
			writeIn(t, "k2.txt")(dir)
		}, "k2.txt"},
		{"on no branch, a commit", func(r *safetyNetRepo, dir string) {
			r.git(dir, "checkout", "-q", "--detach")
			commitIn(t, r.git, "d.txt")(dir)
		}, ""},
		{"on the default branch, a commit", func(r *safetyNetRepo, dir string) {
			r.git(dir, "checkout", "-q", "main")
			commitIn(t, r.git, "m.txt")(dir)
		}, ""},
		{"on its own branch, a commit and a file", func(r *safetyNetRepo, dir string) {
			r.git(dir, "checkout", "-q", "-b", "fix/x")
			commitIn(t, r.git, "x.txt")(dir)
			writeIn(t, "x2.txt")(dir)
		}, "x2.txt"},
	}
	for _, next := range []string{"a new job starts", "the same job's next message"} {
		for _, c := range cases {
			t.Run(next+"/"+c.name, func(t *testing.T) {
				agent := &turnScriptAgent{}
				r := newSafetyNetRepo(t, "1", agent)
				agent.turns = []func(string){func(string) {}, func(string) {}}
				r.start("j1", "cmsg_1", models.AgentModeExecute)
				mainBefore := r.git(r.remote, "rev-parse", "refs/heads/main")
				// The row as the turn's first write leaves it; nairid stops before the save.
				if _, err := r.handler.appState.ChangeJob("j1", func(job *models.JobData) {
					job.UnsavedWork, job.Status = true, models.JobStatusInProgress
				}); err != nil {
					t.Fatal(err)
				}
				c.act(r, r.repo)
				commit := r.git(r.repo, "rev-parse", "HEAD")

				if next == "a new job starts" {
					r.start("j2", "cmsg_2", models.AgentModeExecute)
				} else {
					r.reply("j1", "cmsg_2")
				}

				if !gitSucceeds(r.remote, "cat-file", "-e", commit+"^{commit}") {
					t.Errorf("the commit is not on GitHub")
				}
				if c.file != "" && len(remoteBranchesWith(r, c.file)) == 0 {
					t.Errorf("%s is not on GitHub", c.file)
				}
				if got := r.git(r.remote, "rev-parse", "refs/heads/main"); got != mainBefore {
					t.Errorf("the default branch moved")
				}
			})
		}
	}
}

// A save that fails while the folder is on the default branch keeps the job's own branch, and the
// default branch is never looked up as the job's.
func TestASaveThatFailsOnTheDefaultBranchKeepsTheJobsBranch(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	lock := filepath.Join(r.repo, ".git", "index.lock")
	agent.turns = []func(string){func(dir string) {
		r.git(dir, "checkout", "-q", "main")
		writeIn(t, "m.txt")(dir)
		mark(t, lock)
	}, func(string) {}}
	mainBefore := r.git(r.remote, "rev-parse", "refs/heads/main")

	r.start("j1", "cmsg_1", models.AgentModeExecute)

	if branch := r.job("j1").BranchName; branch == "main" || branch == "" {
		t.Errorf("stored branch %q, want the job's own", branch)
	}
	if calls := r.ghCalls(); strings.Contains(calls, "--head=main ") {
		t.Errorf("the default branch was looked up as the job's: %q", calls)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	r.reply("j1", "cmsg_2")
	if branches := remoteBranchesWith(r, "m.txt"); len(branches) != 1 || branches[0] == "main" {
		t.Errorf("m.txt is on %v, want one branch that is not the default", branches)
	}
	if got := r.git(r.remote, "rev-parse", "refs/heads/main"); got != mainBefore {
		t.Errorf("the default branch moved")
	}
}

// Work of a job that does not go back cleanly at its next turn, because the branch changed on GitHub,
// is saved on a new branch, and the thread says where. The turn starts from the branch as GitHub has it.
func TestWorkThatDoesNotGoBackCleanlyIsSavedOnANewBranch(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	writeText(t, r.repo, ".gitignore", "*.log\n")
	r.git(r.repo, "add", ".gitignore")
	r.git(r.repo, "commit", "-q", "-m", "ignore logs")
	r.git(r.repo, "push", "-q", "origin", "main")
	marker := refuseCommitsWhileMarked(t, r)
	var sawF string
	agent.turns = []func(string){
		func(dir string) { writeText(t, dir, "f.txt", "first\n") },
		func(dir string) {
			writeText(t, dir, "f.txt", "j1 change\n")
			writeIn(t, "j1-new.txt")(dir)
			mark(t, marker)
		},
		func(string) {},
		func(dir string) {
			content, _ := os.ReadFile(filepath.Join(dir, "f.txt"))
			sawF = string(content)
		},
	}
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	r.reply("j1", "cmsg_2")
	j1Branch := r.job("j1").BranchName
	r.start("j2", "cmsg_3", models.AgentModeExecute)
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	writeIn(t, "keep.log")(r.repo)
	person := t.TempDir()
	r.git(person, "clone", "-q", "-b", j1Branch, r.remote, ".")
	writeText(t, person, "f.txt", "person change\n")
	writeIn(t, "j1-new.txt")(person)
	r.git(person, "add", ".")
	r.git(person, "commit", "-q", "-m", "person")
	r.git(person, "push", "-q", "origin", j1Branch)

	notices := r.reply("j1", "cmsg_4")

	if sawF != "person change\n" {
		t.Errorf("the turn saw f.txt %q, want the branch as GitHub has it", sawF)
	}
	if _, err := os.Stat(filepath.Join(r.repo, "keep.log")); err != nil {
		t.Errorf("an ignored file was removed: %v", err)
	}
	savedOn := ""
	for _, branch := range remoteBranchesWith(r, "f.txt") {
		if content, err := exec.Command("git", "-C", r.remote, "show", branch+":f.txt").Output(); err == nil && string(content) == "j1 change\n" {
			savedOn = branch
		}
	}
	if savedOn == "" {
		t.Fatalf("job 1's change is not on GitHub; notices %q", notices)
	}
	want := "Work saved on branch " + savedOn + ". No PR is open."
	if !strings.Contains(strings.Join(notices, "\n"), want) {
		t.Errorf("notices %q, want %q", notices, want)
	}
	for _, notice := range notices {
		if strings.Contains(notice, "could not save") {
			t.Errorf("notice %q", notice)
		}
	}
}

// Work nairid sets aside is not on the stash list, so an agent's own `git stash pop` never brings
// another job's files into its turn.
func TestAnAgentsStashPopNeverPicksUpAnotherJobsWork(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	marker := refuseCommitsWhileMarked(t, r)
	agent.turns = []func(string){
		func(dir string) {
			writeIn(t, "a-draft.txt")(dir)
			mark(t, marker)
		},
		func(dir string) {
			_ = os.Remove(marker)
			_ = exec.Command("git", "-C", dir, "stash", "pop").Run()
			writeIn(t, "b.txt")(dir)
		},
	}
	r.start("jA", "cmsg_1", models.AgentModeExecute)

	r.start("jB", "cmsg_2", models.AgentModeExecute)

	if branches := remoteBranchesWith(r, "a-draft.txt"); len(branches) != 0 {
		t.Errorf("job A's file is on %v", branches)
	}
	if !r.remoteHas(r.job("jB").BranchName, "b.txt") {
		t.Errorf("job B's work was not saved")
	}
	if setAsideRefsOf(r, "jA") == "" {
		t.Errorf("job A's files are not set aside for it")
	}
}

// A file put in by hand after a turn whose push failed is not the job's: its commits are pushed, the
// file is set aside and never pushed.
func TestAFilePutInByHandAfterAFailedPushIsNeverPushed(t *testing.T) {
	type run struct{ next, maxConcurrency string }
	runs := []run{{"the same job's next message", "1"}, {"another job starts", "1"}, {"the same job's next message", "2"}}
	for _, c := range runs {
		t.Run(c.next+"/"+c.maxConcurrency, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, c.maxConcurrency, agent)
			agent.turns = []func(string){writeIn(t, "fix.txt"), func(string) {}}
			r.refuseEveryPush(true)
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			r.refuseEveryPush(false)
			folder := r.repo
			if worktree := r.job("j1").WorktreePath; worktree != "" {
				folder = worktree
			}
			writeText(t, folder, "by-hand.env", "PERSONAL_NOTE=x\n")

			if c.next == "another job starts" {
				r.start("j2", "cmsg_2", models.AgentModeExecute)
			} else {
				r.reply("j1", "cmsg_2")
			}

			if branches := remoteBranchesWith(r, "by-hand.env"); len(branches) != 0 {
				t.Errorf("the file put in by hand is on %v", branches)
			}
			if !r.remoteHas(r.job("j1").BranchName, "fix.txt") {
				t.Errorf("the job's own work was not saved")
			}
			if _, err := os.Stat(filepath.Join(folder, "by-hand.env")); err != nil && setAsideRefsOf(r, "no-job") == "" {
				t.Errorf("the file put in by hand is gone")
			}
		})
	}
}

// No git output, hook output, address or branch-name formatting reaches a thread.
func TestNoGitTextReachesAThread(t *testing.T) {
	for _, refuse := range []bool{false, true} {
		agent := &turnScriptAgent{}
		r := newSafetyNetRepo(t, "1", agent)
		agent.turns = []func(string){func(dir string) {
			r.git(dir, "checkout", "-q", "-b", "fix/<!here>`x`|y")
			writeIn(t, "t.txt")(dir)
		}}
		r.refuseEveryPush(refuse)
		for _, notice := range r.start("j1", "cmsg_1", models.AgentModeExecute) {
			if strings.ContainsAny(notice, "<>`|") || strings.Contains(notice, "!here") ||
				(strings.HasPrefix(notice, "Work saved on") && !strings.HasPrefix(notice, "Work saved on branch ") && notice != "Work saved on another branch. No PR is open.") {
				t.Errorf("push refused %v: notice %q", refuse, notice)
			}
		}
	}

	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	hook := "#!/bin/sh\necho 'error: see https://github.com/acme/api/pull/9 and <!channel>'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(r.repo, ".git", "hooks", "pre-commit"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	agent.turns = []func(string){writeIn(t, "h.txt")}
	for _, notice := range r.start("j1", "cmsg_1", models.AgentModeExecute) {
		if strings.Contains(notice, "github.com") || strings.Contains(notice, "channel") || strings.ContainsAny(notice, "<>") {
			t.Errorf("hook output reached the thread: %q", notice)
		}
	}
}

// Files of another job that cannot be set aside keep the next job's turn from running in the folder,
// and that turn is not closed with an error.
func TestFilesOfAnotherJobThatCannotBeSetAsideLeaveTheTurnForLater(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	locked := filepath.Join(r.repo, "locked.bin")
	t.Cleanup(func() { _ = os.Chmod(locked, 0o600) })
	ranB := false
	agent.turns = []func(string){func(dir string) {
		writeIn(t, "a.txt")(dir)
		writeIn(t, "locked.bin")(dir)
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
	}, func(string) { ranB = true }}
	r.start("jA", "cmsg_1", models.AgentModeExecute)

	r.handler.runTurn("jB", "cmsg_2", func(ctx context.Context) error {
		return r.handler.handleStartConversation(ctx, startOf("jB", "cmsg_2"))
	})

	for _, notice := range r.noticesOf("cmsg_2") {
		if strings.HasPrefix(notice, "nairid encountered error:") {
			t.Errorf("the turn was closed: %q", notice)
		}
	}
	if ranB {
		t.Errorf("job B ran with job A's files in the folder")
	}
	if _, err := os.Stat(filepath.Join(r.repo, "a.txt")); err != nil && len(remoteBranchesWith(r, "a.txt")) == 0 && setAsideRefsOf(r, "jA") == "" {
		t.Errorf("job A's file is lost")
	}
}

func openPRNow(r *safetyNetRepo, number string) {
	r.openPRs(`[{"number":` + number + `,"url":"https://github.com/acme/api/pull/` + number + `","createdAt":"` +
		time.Now().UTC().Format(time.RFC3339) + `","isCrossRepository":false}]`)
}

// With nothing to save, the folder's branch is not moved, also when origin's default branch cannot be
// checked: the PR the agent opened on its own branch is the job's and gets its card.
func TestThePRTheAgentOpensOnItsOwnBranchIsTheJobsWhenTheDefaultCannotBeChecked(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	r.git(r.repo, "config", "remote.origin.pushurl", r.remote+"/")
	agent.turns = []func(string){func(dir string) {
		r.git(dir, "checkout", "-q", "-b", "fix/own")
		commitIn(t, r.git, "own.txt")(dir)
		r.git(dir, "push", "-q", "origin", "fix/own")
		openPRNow(r, "12")
	}}

	notices := r.start("j1", "cmsg_1", models.AgentModeExecute)

	if branch := r.job("j1").BranchName; branch != "fix/own" {
		t.Errorf("job branch %q, want fix/own", branch)
	}
	if !strings.Contains(strings.Join(notices, "\n"), "Agent opened a [pull request](https://github.com/acme/api/pull/12)") {
		t.Errorf("notices %q, want the PR card", notices)
	}
	if moved := r.git(r.repo, "branch", "--list", "nairid/*", "--points-at", "fix/own"); moved != "" {
		t.Errorf("a new branch was made: %q", moved)
	}
}

// An agent that goes back to the default branch after it opened its PR, with nothing to save, leaves
// the job on its PR's branch and makes no new branch.
func TestAnAgentBackOnTheDefaultBranchAfterItsPRMakesNoNewBranch(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	agent.turns = []func(string){func(dir string) {
		r.git(dir, "checkout", "-q", "-b", "fix/own")
		commitIn(t, r.git, "own.txt")(dir)
		r.git(dir, "push", "-q", "origin", "fix/own")
		openPRNow(r, "13")
	}, func(dir string) { r.git(dir, "checkout", "-q", "main") }}
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	branchesBefore := r.git(r.repo, "branch", "--format=%(refname:short)")

	r.reply("j1", "cmsg_2")

	if branch := r.job("j1").BranchName; branch != "fix/own" {
		t.Errorf("job branch %q, want fix/own", branch)
	}
	if after := r.git(r.repo, "branch", "--format=%(refname:short)"); after != branchesBefore {
		t.Errorf("branches changed from %q to %q", branchesBefore, after)
	}
}

// In secure mode the first work-saved notice of a job says why the agent did not push and how to allow
// it; later notices of the job do not repeat that.
func TestSecureModeIsExplainedOncePerJob(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	r.handler.SetSecureMode(true)
	agent.turns = []func(string){writeIn(t, "one.txt"), writeIn(t, "two.txt")}

	first := r.start("j1", "cmsg_1", models.AgentModeExecute)
	second := r.reply("j1", "cmsg_2")

	branch := r.job("j1").BranchName
	saved := "Work saved on branch " + branch + ". No PR is open."
	explained := saved + " This agent runs in secure mode, so it cannot push or open PRs by itself. How to allow it: https://nairi.ai/docs/help/secure-mode-pull-requests"
	if len(first) != 1 || first[0] != explained {
		t.Errorf("first notices %q, want %q", first, explained)
	}
	if len(second) != 1 || second[0] != saved {
		t.Errorf("second notices %q, want %q", second, saved)
	}
}

// A change inside a submodule's own folder is that repository's, not the job's to save, so it does not
// bring a notice at every turn.
func TestAChangeInsideASubmoduleBringsNoNotice(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	sub := t.TempDir()
	r.git(sub, "init", "-q", "-b", "main")
	r.git(sub, "commit", "-q", "--allow-empty", "-m", "sub")
	r.git(r.repo, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "sub")
	r.git(r.repo, "commit", "-q", "-m", "add sub")
	r.git(r.repo, "push", "-q", "origin", "main")
	agent.turns = []func(string){func(dir string) { writeIn(t, "inside.txt")(filepath.Join(dir, "sub")) }, func(string) {}}

	first := r.start("j1", "cmsg_1", models.AgentModeExecute)
	second := r.reply("j1", "cmsg_2")

	if len(first)+len(second) != 0 {
		t.Errorf("notices %q %q, want none", first, second)
	}
}
