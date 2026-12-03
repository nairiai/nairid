package handlers

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nairid/models"
)

// A follow-up where the job's PR was merged on GitHub and the pull of its branch conflicts with the job's
// cut-short work. The pull comes first, so the conflict handling moves the job, once, to a new branch with
// its work; the merged-PR check then asks GitHub nothing about a branch the turn just made. The agent is
// told one thing, the stored branch is the folder's, and the turn runs the same git commands as when the
// PR is still open.
func TestAMergedPRAndAPullConflictInOneTurnMoveTheJobOnce(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			verbs := map[string]map[string]int{}
			for _, state := range []string{"OPEN", "MERGED"} {
				t.Run("PR "+state, func(t *testing.T) { verbs[state] = mergedPRAndConflictTurn(t, setup.maxConcurrency, state) })
			}
			if !maps.Equal(verbs["OPEN"], verbs["MERGED"]) {
				t.Errorf("git commands of the turn: with the PR open %v, with it merged %v", verbs["OPEN"], verbs["MERGED"])
			}
		})
	}
}

func mergedPRAndConflictTurn(t *testing.T, maxConcurrency, state string) map[string]int {
	inner := &turnScriptAgent{}
	r := newSafetyNetRepo(t, maxConcurrency, inner)
	agent := recordPrompts(t, r, inner)
	setPR := prsPerBranch(t, r)
	var mu sync.Mutex
	var branches [][2]string
	inner.turns = []func(string){
		func(dir string) {
			writeText(t, dir, "f.txt", "base\n")
			r.git(dir, "add", "f.txt")
			r.git(dir, "commit", "-q", "-m", "agent: f.txt")
			r.git(dir, "push", "-q", "-u", "origin", "HEAD")
			setPR(r.git(dir, "branch", "--show-current"), 41)
		},
		func(dir string) {
			folder, _ := exec.Command("git", "-C", dir, "branch", "--show-current").Output()
			stored, _ := r.handler.appState.GetJobData("j1")
			mu.Lock()
			branches = append(branches, [2]string{stored.BranchName, strings.TrimSpace(string(folder))})
			mu.Unlock()
		},
		func(string) {},
	}
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	oldBranch, _ := cutShortWithAPersonsCommit(t, r, "j1")
	answer := fmt.Sprintf(`[{"number":41,"url":"https://github.com/acme/api/pull/41","state":%q,"createdAt":%q,"isCrossRepository":false}]`,
		state, time.Now().UTC().Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(r.ghDir, "prs-"+strings.ReplaceAll(oldBranch, "/", "_")+".json"), []byte(answer), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(t.TempDir(), "git-calls")
	gitWrapper(t, "echo \"$*\" >> '"+calls+"'")
	ghBefore := r.ghCalls()

	second := r.reply("j1", "cmsg_2")
	gitCalls, _ := os.ReadFile(calls)
	job := r.job("j1")
	moved := job.BranchName
	if moved == oldBranch {
		t.Fatalf("the job stayed on %s", oldBranch)
	}
	if want := "Work saved on branch " + moved + ". No PR is open."; len(second) != 1 || second[0] != want {
		t.Errorf("turn 2 notices %q, want %q", second, want)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(branches) != 1 || branches[0] != [2]string{moved, moved} {
		t.Errorf("during turn 2 the stored branch and the folder's branch were %q, want both %s", branches, moved)
	}
	if job.PullRequestID != "" {
		t.Errorf("the job still counts PR #%s as its open PR", job.PullRequestID)
	}
	if got := r.git(r.remote, "show", "refs/heads/"+moved+":f.txt"); got != "interrupted" {
		t.Errorf("f.txt on GitHub's %s = %q, want the job's work", moved, got)
	}
	if asked := strings.TrimPrefix(r.ghCalls(), ghBefore); strings.Contains(asked, "--state=all") {
		t.Errorf("GitHub was asked for the PRs of a branch the turn just made:\n%s", asked)
	}
	note := fmt.Sprintf(pullConflictNote, oldBranch)
	message, system := agent.turn(t, 2)
	told := message + "\n" + system
	if !strings.Contains(message, note) {
		t.Errorf("turn 2: the agent's message does not carry %q:\n%s", note, message)
	}
	if fresh := strings.Count(told, "You are on a fresh branch."); fresh != strings.Count(told, note) {
		t.Errorf("turn 2: the agent is told about a fresh branch other than by the conflict note:\n%s", told)
	}
	if strings.Contains(told, "PR #41 was") {
		t.Errorf("turn 2: the agent is also told the PR ended:\n%s", told)
	}

	if third := r.reply("j1", "cmsg_3"); len(third) != 0 {
		t.Errorf("turn 3 notices %q, want none", third)
	}
	if message, system := agent.turn(t, 3); strings.Contains(message+system, "fresh branch") {
		t.Errorf("turn 3: the agent is told again that it moved:\n%s\n%s", message, system)
	}
	return gitVerbs(string(gitCalls))
}

// gitVerbs counts git's subcommands in calls, one call per line.
func gitVerbs(calls string) map[string]int {
	verbs := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(calls), "\n") {
		fields := strings.Fields(line)
		i := 0
		for i < len(fields) && strings.HasPrefix(fields[i], "-") {
			if fields[i] == "-C" || fields[i] == "-c" {
				i++
			}
			i++
		}
		if i < len(fields) {
			verbs[fields[i]]++
		}
	}
	return verbs
}

// A look-only follow-up whose folder holds a pull that stopped halfway. The stopped pull is undone before
// the look-only check notes where the folder stands, so the turn runs on the job's own branch, nothing
// moves and no warning is sent. When it cannot be undone, the job waits with one text, and runs once the
// folder is fixed.
func TestALookOnlyFollowUpInAFolderWithAStoppedPull(t *testing.T) {
	for _, setup := range safetyNetSetups {
		for _, undoFails := range []bool{false, true} {
			name := setup.name + ", the pull is undone"
			if undoFails {
				name = setup.name + ", the pull cannot be undone"
			}
			t.Run(name, func(t *testing.T) {
				inner := &turnScriptAgent{}
				r := newSafetyNetRepo(t, setup.maxConcurrency, inner)
				agent := recordPrompts(t, r, inner)
				var mu sync.Mutex
				var ran []string
				onBranch := func(dir string) {
					folder, _ := exec.Command("git", "-C", dir, "branch", "--show-current").Output()
					mu.Lock()
					defer mu.Unlock()
					ran = append(ran, strings.TrimSpace(string(folder)))
				}
				turnsRan := func() []string {
					mu.Lock()
					defer mu.Unlock()
					return append([]string(nil), ran...)
				}
				inner.turns = []func(string){func(string) {}, onBranch, onBranch, onBranch}
				r.start("j1", "cmsg_1", models.AgentModeAsk)
				job := r.job("j1")
				dir, branch := cmp.Or(job.WorktreePath, r.repo), job.BranchName
				stopAPullHalfway(t, r, dir)
				broken := filepath.Join(t.TempDir(), "broken")
				if undoFails {
					mark(t, broken)
					gitWrapper(t, "if [ \"$1 $2\" = \"rebase --abort\" ] && [ -f '"+broken+"' ]; then exit 1; fi")
				}
				ghBefore := r.ghCalls()
				runTurn := func(id string) []string {
					r.handler.runTurn("j1", id, func(ctx context.Context) error {
						return r.handler.handleUserMessage(ctx, followUpTo("j1", id))
					})
					return r.noticesOf(id)
				}

				if undoFails {
					for turn, id := range []string{"cmsg_2", "cmsg_3"} {
						notices := runTurn(id)
						if turn == 0 && (len(notices) != 1 || notices[0] != pullNotUndoneText) {
							t.Errorf("turn 2 notices %q, want once %q", notices, pullNotUndoneText)
						}
						if turn > 0 && len(notices) != 0 {
							t.Errorf("turn 3 notices %q, want none", notices)
						}
					}
					if ran := turnsRan(); len(ran) != 0 {
						t.Errorf("the agent ran %d turns in a folder in the middle of a pull", len(ran))
					}
					if err := os.Remove(broken); err != nil {
						t.Fatal(err)
					}
				}
				id := "cmsg_4"
				if notices := runTurn(id); len(notices) != 0 {
					t.Errorf("the turn on the undone pull sent %q, want nothing", notices)
				}
				if ran := turnsRan(); len(ran) != 1 || ran[0] != branch {
					t.Errorf("the agent ran on branches %q, want once on the job's %s", ran, branch)
				}
				if got := r.job("j1").BranchName; got != branch {
					t.Errorf("the stored branch is %s, want the job's %s", got, branch)
				}
				if got := r.git(dir, "show", "HEAD:f.txt"); got != "mine" {
					t.Errorf("f.txt at the folder's HEAD = %q, want the job's own commit back", got)
				}
				if asked := strings.TrimPrefix(r.ghCalls(), ghBefore); asked != "" {
					t.Errorf("a look-only follow-up asked GitHub:\n%s", asked)
				}
				message, system := agent.turn(t, 2)
				if strings.Contains(message+system, "fresh branch") {
					t.Errorf("the look-only agent is told about a fresh branch:\n%s\n%s", message, system)
				}
				if !strings.Contains(message+system, lookOnlyRule) {
					t.Errorf("the look-only agent is not told its rule:\n%s\n%s", message, system)
				}
			})
		}
	}
}

// stopAPullHalfway leaves dir in the middle of a rebase that stopped on a conflict in f.txt, on no
// branch, as a pull of an older version could.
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
