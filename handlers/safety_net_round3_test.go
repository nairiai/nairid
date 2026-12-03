package handlers

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nairid/models"
)

// keptSomewhere says whether file with text is on GitHub, on a local branch, or in work nairid keeps
// under its own refs.
func keptSomewhere(r *safetyNetRepo, file, text string) bool {
	for _, branch := range remoteBranchesWith(r, file) {
		if content, err := gitShow(r.remote, branch+":"+file); err == nil && strings.Contains(content, text) {
			return true
		}
	}
	for _, ref := range strings.Fields(r.git(r.repo, "for-each-ref", "--format=%(refname)", "refs/heads/", "refs/nairid/")) {
		for _, tree := range []string{ref, ref + "^3"} {
			if content, err := gitShow(r.repo, tree+":"+file); err == nil && strings.Contains(content, text) {
				return true
			}
		}
	}
	return false
}

func gitShow(dir, object string) (string, error) {
	out, err := gitOutputIn(dir, "show", object)
	return out, err
}

func gitOutputIn(dir string, args ...string) (string, error) {
	cmd := gitCommand(dir, args...)
	out, err := cmd.Output()
	return string(out), err
}

func gitCommand(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	return cmd
}

func commitKept(r *safetyNetRepo, commit string) bool {
	if gitSucceeds(r.remote, "cat-file", "-e", commit+"^{commit}") {
		return true
	}
	refs, _ := gitOutputIn(r.repo, "for-each-ref", "--contains", commit, "--format=%(refname)", "refs/heads/", "refs/nairid/")
	return strings.TrimSpace(refs) != ""
}

// Two set-aside pieces of one job where the newer does not go back cleanly: nothing of either is lost.
func TestTwoSetAsidePiecesWhereTheNewerDoesNotGoBackLoseNothing(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	agent.turns = []func(string){func(string) {}, func(string) {}}
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	writeText(t, r.repo, "f.txt", "piece one\n")
	writeText(t, r.repo, "unique1.txt", "only in piece one")
	if _, err := r.handler.gitUseCase.SetWorkAside("", "j1"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	writeText(t, r.repo, "f.txt", "piece two\n")
	writeText(t, r.repo, "unique2.txt", "only in piece two")
	if _, err := r.handler.gitUseCase.SetWorkAside("", "j1"); err != nil {
		t.Fatal(err)
	}

	r.reply("j1", "cmsg_2")

	for file, text := range map[string]string{"unique1.txt": "only in piece one", "f.txt": "piece one", "unique2.txt": "only in piece two"} {
		if !keptSomewhere(r, file, text) {
			t.Errorf("%s (%q) is lost", file, text)
		}
	}
}

// Commits on the local default branch that no turn end saved are kept under a ref of nairid's own
// before the next new job resets the branch.
func TestCommitsOnTheLocalDefaultBranchAreKeptAtTheNextJob(t *testing.T) {
	cases := map[string]struct {
		mode models.AgentMode
		act  func(r *safetyNetRepo, dir string) string
	}{
		"a look-only job commits on the default branch": {models.AgentModeAsk, func(r *safetyNetRepo, dir string) string {
			r.git(dir, "checkout", "-q", "main")
			commitIn(t, r.git, "look.txt")(dir)
			return r.git(dir, "rev-parse", "HEAD")
		}},
		"an agent commits on the default branch and goes back to its branch": {models.AgentModeExecute, func(r *safetyNetRepo, dir string) string {
			own := r.git(dir, "branch", "--show-current")
			r.git(dir, "checkout", "-q", "main")
			commitIn(t, r.git, "m.txt")(dir)
			commit := r.git(dir, "rev-parse", "HEAD")
			r.git(dir, "checkout", "-q", own)
			return commit
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, "1", agent)
			var commit string
			agent.turns = []func(string){func(dir string) { commit = c.act(r, dir) }, func(string) {}}
			r.start("j1", "cmsg_1", c.mode)

			r.start("j2", "cmsg_2", models.AgentModeExecute)

			if !commitKept(r, commit) {
				t.Errorf("the commit is lost")
			}
		})
	}

	t.Run("the save fails on a lock and the job ends while locked", func(t *testing.T) {
		agent := &turnScriptAgent{}
		r := newSafetyNetRepo(t, "1", agent)
		lock := filepath.Join(r.repo, ".git", "index.lock")
		var commit string
		agent.turns = []func(string){func(dir string) {
			r.git(dir, "checkout", "-q", "main")
			commitIn(t, r.git, "m.txt")(dir)
			commit = r.git(dir, "rev-parse", "HEAD")
			mark(t, lock)
		}, func(string) {}}
		r.start("j1", "cmsg_1", models.AgentModeExecute)
		job := r.job("j1")
		job.UpdatedAt, job.PullRequestID = time.Now().Add(-26*time.Hour), "none"
		if err := r.handler.appState.UpdateJobData("j1", *job); err != nil {
			t.Fatal(err)
		}
		_ = r.handler.checkJobIdleness("j1", *r.job("j1"))
		if err := os.Remove(lock); err != nil {
			t.Fatal(err)
		}

		r.start("j2", "cmsg_2", models.AgentModeExecute)

		if !commitKept(r, commit) {
			t.Errorf("the commit is lost")
		}
	})
}

// A file put in by hand after the job's commit was refused is not the job's: it is never pushed, and
// the job's own files are saved at its next turn.
func TestAFilePutInByHandAfterARefusedCommitIsNeverPushed(t *testing.T) {
	type run struct{ next, maxConcurrency string }
	for _, c := range []run{{"the same job's next message", "1"}, {"another job starts", "1"}, {"the same job's next message", "2"}} {
		t.Run(c.next+"/"+c.maxConcurrency, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, c.maxConcurrency, agent)
			marker := refuseCommitsWhileMarked(t, r)
			agent.turns = []func(string){func(dir string) {
				writeText(t, dir, "fix.txt", "the job's fix")
				mark(t, marker)
			}, func(string) {}}
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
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
			if !keptSomewhere(r, "fix.txt", "the job's fix") {
				t.Errorf("the job's own file is lost")
			}
			if c.next != "another job starts" && !r.remoteHas(r.job("j1").BranchName, "fix.txt") {
				t.Errorf("the job's own file was not saved at its next turn")
			}
		})
	}
}

// A turn that waits for a folder nairid could not make safe is told so once, however often the
// message comes again, and never with the text that closes a job.
func TestAWaitingTurnIsToldOnce(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	locked := filepath.Join(r.repo, "locked.bin")
	t.Cleanup(func() { _ = os.Chmod(locked, 0o600) })
	agent.turns = []func(string){func(dir string) {
		writeIn(t, "a.txt")(dir)
		writeIn(t, "locked.bin")(dir)
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
	}}
	r.start("jA", "cmsg_1", models.AgentModeExecute)

	for range 3 {
		r.handler.runTurn("jB", "cmsg_2", func(ctx context.Context) error {
			return r.handler.handleStartConversation(ctx, startOf("jB", "cmsg_2"))
		})
	}

	want := "Nairi cannot start this turn: the agent's folder holds files of another task that could not be moved aside. Ask your admin to check the agent's folder."
	if notices := r.noticesOf("cmsg_2"); len(notices) != 1 || notices[0] != want {
		t.Errorf("notices %q, want once %q", notices, want)
	}
}

// Work that does not go back cleanly and cannot be saved on a new branch either stays set aside, and
// the thread is not told again at every turn.
func TestWorkThatCannotGoBackOrBeSavedStaysSetAsideQuietly(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	marker := refuseCommitsWhileMarked(t, r)
	agent.turns = []func(string){
		func(dir string) { writeText(t, dir, "g.txt", "first\n") },
		func(dir string) {
			writeText(t, dir, "g.txt", "j1 change\n")
			mark(t, marker)
		},
		func(string) {}, func(string) {}, func(string) {},
	}
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	r.reply("j1", "cmsg_2")
	j1Branch := r.job("j1").BranchName
	r.start("j2", "cmsg_3", models.AgentModeExecute)
	person := t.TempDir()
	r.git(person, "clone", "-q", "-b", j1Branch, r.remote, ".")
	writeText(t, person, "g.txt", "person change\n")
	r.git(person, "add", ".")
	r.git(person, "commit", "-q", "-m", "person")
	r.git(person, "push", "-q", "origin", j1Branch)

	later := append(r.reply("j1", "cmsg_4"), r.reply("j1", "cmsg_5")...)

	if !keptSomewhere(r, "g.txt", "j1 change") {
		t.Errorf("job 1's change is lost")
	}
	for _, notice := range later {
		if strings.Contains(notice, "could not save") {
			t.Errorf("notice %q at a later turn", notice)
		}
	}
}

// A job whose first turn failed before the tool made a session starts over; its thread is still told
// about secure mode only once.
func TestSecureModeIsExplainedOnceAlsoAfterAStartOver(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	r.handler.SetSecureMode(true)
	agent.turns = []func(string){writeIn(t, "one.txt"), writeIn(t, "two.txt")}
	agent.failFirstTurn = errors.New("the tool stopped before a session")

	if err := r.handler.handleStartConversation(context.Background(), startOf("j1", "cmsg_1")); err == nil {
		t.Fatalf("want the first turn to fail")
	}
	first := r.noticesOf("cmsg_1")
	second := r.reply("j1", "cmsg_2")

	explained := 0
	for _, notice := range append(first, second...) {
		if strings.Contains(notice, "secure mode") {
			explained++
		}
	}
	if explained != 1 {
		t.Errorf("secure mode explained %d times in %q %q, want once", explained, first, second)
	}
}

// With one job at a time, the work in the shared folder is the job's whose turn was the last there.
func TestTheSharedFolderWorkIsTheJobsWithTheLatestTurn(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	agent.turns = []func(string){func(string) {}, func(string) {}, func(string) {}}
	r.start("jA", "cmsg_1", models.AgentModeExecute)
	r.start("jB", "cmsg_2", models.AgentModeExecute)
	branchA := r.job("jA").BranchName
	now := time.Now()
	for i := range 8 {
		older := models.JobData{JobID: "old" + string(rune('a'+i)), BranchName: "nairid/old-" + string(rune('a'+i)), Mode: models.AgentModeExecute,
			Status: models.JobStatusCompleted, UnsavedWork: true, LastTurnAt: now.Add(-time.Hour), UpdatedAt: now}
		if err := r.handler.appState.UpdateJobData(older.JobID, older); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.handler.appState.ChangeJob("jA", func(job *models.JobData) { job.UnsavedWork, job.LastTurnAt = true, now.Add(-time.Minute) }); err != nil {
		t.Fatal(err)
	}
	if _, err := r.handler.appState.ChangeJob("jB", func(job *models.JobData) { job.UnsavedWork, job.LastTurnAt = true, now }); err != nil {
		t.Fatal(err)
	}
	writeText(t, r.repo, "b.txt", "B's work")

	r.start("jC", "cmsg_3", models.AgentModeExecute)

	if !r.remoteHas(r.job("jB").BranchName, "b.txt") || r.job("jB").UnsavedWork {
		t.Errorf("B's work was not saved for B")
	}
	if r.job("jA").BranchName != branchA {
		t.Errorf("job A's branch changed to %q", r.job("jA").BranchName)
	}
	for i := range 8 {
		if job := r.job("old" + string(rune('a'+i))); job.BranchName != "nairid/old-"+string(rune('a'+i)) {
			t.Errorf("an older job got the work: %s on %s", job.JobID, job.BranchName)
		}
	}
}

// A branch name with characters a thread would read as formatting is not pushed: the work goes to a
// new job branch, so the notice names a branch that is on GitHub.
func TestTheBranchAWorkSavedNoticeNamesIsOnGitHub(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	agent.turns = []func(string){func(dir string) {
		r.git(dir, "checkout", "-q", "-b", "fix/<!here>`x`|y")
		writeIn(t, "t.txt")(dir)
	}}

	notices := r.start("j1", "cmsg_1", models.AgentModeExecute)

	if len(notices) != 1 || !strings.HasPrefix(notices[0], "Work saved on branch ") {
		t.Fatalf("notices %q", notices)
	}
	branch := strings.TrimSuffix(strings.TrimPrefix(notices[0], "Work saved on branch "), ". No PR is open.")
	if !r.remoteHas(branch, "t.txt") {
		t.Errorf("the notice names %q, which does not hold the work on GitHub", branch)
	}
}
