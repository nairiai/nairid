package handlers

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"nairid/models"
)

func TestWorkSavedNamesABranchOnlyWhenItIsAPlainGitName(t *testing.T) {
	cases := []struct {
		branch         string
		noPRKnown      bool
		tellSecureMode bool
		want           string
	}{
		{"nairid/fix-login-20261203", true, false, "Work saved on branch nairid/fix-login-20261203. No PR is open."},
		{"fix/<!here>", true, false, "Work saved on another branch. No PR is open."},
		{"<@U123>", true, false, "Work saved on another branch. No PR is open."},
		{"nairid/fix-login-20261203", true, true, "Work saved on branch nairid/fix-login-20261203. No PR is open. This agent runs in secure mode, so it cannot push or open PRs by itself. How to allow it: https://nairi.ai/docs/help/secure-mode-pull-requests"},
		{"*bold*", true, true, "Work saved on another branch. No PR is open. This agent runs in secure mode, so it cannot push or open PRs by itself. How to allow it: https://nairi.ai/docs/help/secure-mode-pull-requests"},
		{"nairid/fix-login-20261203", false, false, "Work saved on branch nairid/fix-login-20261203."},
		{"fix/<!here>", false, false, "Work saved on another branch."},
		{"nairid/fix-login-20261203", false, true, "Work saved on branch nairid/fix-login-20261203. This agent runs in secure mode, so it cannot push or open PRs by itself. How to allow it: https://nairi.ai/docs/help/secure-mode-pull-requests"},
		{"*bold*", false, true, "Work saved on another branch. This agent runs in secure mode, so it cannot push or open PRs by itself. How to allow it: https://nairi.ai/docs/help/secure-mode-pull-requests"},
	}
	for _, c := range cases {
		if got := workSavedNotice(c.branch, c.noPRKnown, c.tellSecureMode); got != c.want {
			t.Errorf("branch %q, no PR known %v, secure mode told %v:\n got %q\nwant %q", c.branch, c.noPRKnown, c.tellSecureMode, got, c.want)
		}
	}
}

// On the person's own machine their admin can check the agent's folder; a hosted agent runs in managed mode,
// where only Nairi can.
func TestATurnThatCannotStartSaysWhoCanHelpWhereTheAgentRuns(t *testing.T) {
	cases := []struct {
		execUser       string
		waits, notUndo string
	}{
		{"",
			"Nairi cannot start this turn: the agent's folder holds files of another job that could not be moved aside. Ask your admin to check the agent's folder.",
			"Nairi cannot start this turn: the agent's folder could not be brought up to date with GitHub, and that could not be undone. Ask your admin to check the agent's folder."},
		{"agentrunner",
			"Nairi cannot start this turn: the agent's folder holds files of another job that could not be moved aside. Contact Nairi support.",
			"Nairi cannot start this turn: the agent's folder could not be brought up to date with GitHub, and that could not be undone. Contact Nairi support."},
	}
	for _, c := range cases {
		t.Setenv("AGENT_EXEC_USER", c.execUser)
		if got := turnWaitsNotice(); got != c.waits {
			t.Errorf("AGENT_EXEC_USER=%q:\n got %q\nwant %q", c.execUser, got, c.waits)
		}
		if got := pullNotUndoneNotice(); got != c.notUndo {
			t.Errorf("AGENT_EXEC_USER=%q:\n got %q\nwant %q", c.execUser, got, c.notUndo)
		}
	}
}

// stopAPullHalfway leaves the folder in the middle of a rebase onto a person's commit that conflicts with the
// job's, as a pull that stopped halfway does.
func stopAPullHalfway(t *testing.T, r *safetyNetRepo, dir string) {
	t.Helper()
	writeText(t, dir, "f.txt", "mine")
	r.git(dir, "add", "f.txt")
	r.git(dir, "commit", "-q", "-m", "the job's commit")
	other := t.TempDir()
	r.git(other, "clone", "-q", r.remote, ".")
	writeText(t, other, "f.txt", "theirs")
	r.git(other, "add", "f.txt")
	r.git(other, "commit", "-q", "-m", "a person's commit")
	r.git(other, "push", "-q", "origin", "HEAD:refs/heads/theirs")
	r.git(dir, "fetch", "-q", "origin", "theirs")
	if err := exec.Command("git", "-C", dir, "rebase", "FETCH_HEAD").Run(); err == nil {
		t.Fatal("the rebase did not stop")
	}
	if current := r.git(dir, "branch", "--show-current"); current != "" {
		t.Fatalf("the folder is on %s, want no branch", current)
	}
}

// When nairid undoes a stopped pull and then git cannot read the folder, the turn waits as for a pull it could
// not undo: the thread is told once, in nairid's words, with no folder path and no git text, and the job does
// not end.
func TestAFolderThatCannotBeReadAfterAStoppedPullIsUndoneMakesTheTurnWait(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			var mu sync.Mutex
			ran := 0
			agent := &turnScriptAgent{}
			agent.turns = []func(string){func(string) {}, func(string) { mu.Lock(); ran++; mu.Unlock() }, func(string) { mu.Lock(); ran++; mu.Unlock() }}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			job := r.job("j1")
			dir := cmp.Or(job.WorktreePath, r.repo)
			stopAPullHalfway(t, r, dir)
			marks := t.TempDir()
			broken, undone := filepath.Join(marks, "broken"), filepath.Join(marks, "undone")
			mark(t, broken)
			gitWrapper(t, "if [ \"$1 $2\" = \"rebase --abort\" ]; then touch '"+undone+"'; fi\n"+
				"if [ \"$1\" = \"status\" ] && [ -f '"+undone+"' ] && [ -f '"+broken+"' ]; then echo \"fatal: cannot read "+dir+"/.git/index\" >&2; exit 128; fi")
			runTurn := func(id string) []string {
				r.handler.runTurn("j1", id, func(ctx context.Context) error {
					return r.handler.handleUserMessage(ctx, followUpTo("j1", id))
				})
				return r.noticesOf(id)
			}

			notices := runTurn("cmsg_2")

			want := "Nairi cannot start this turn: the agent's folder could not be brought up to date with GitHub, and that could not be undone. Ask your admin to check the agent's folder."
			if len(notices) != 1 || notices[0] != want {
				t.Errorf("notices %q, want once %q", notices, want)
			}
			mu.Lock()
			if ran != 0 {
				t.Errorf("the agent ran %d times in a folder git could not read", ran)
			}
			mu.Unlock()
			if _, exists := r.handler.appState.GetJobData("j1"); !exists {
				t.Error("the job ended")
			}

			if err := os.Remove(broken); err != nil {
				t.Fatal(err)
			}
			for _, notice := range runTurn("cmsg_3") {
				if notice == want || strings.Contains(notice, "nairid encountered error") || strings.Contains(notice, dir) {
					t.Errorf("after the fix the thread got %q", notice)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if ran != 1 {
				t.Errorf("after the fix the agent ran %d times, want once", ran)
			}
		})
	}
}
