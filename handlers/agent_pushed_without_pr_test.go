package handlers

import (
	"cmp"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nairid/clients"
	"nairid/internal/testsupport"
	"nairid/models"
	"nairid/usecases"
)

// newRepoThatKnowsItsDefault is newSafetyNetRepo whose clone knows origin's default branch, as every clone
// made by git clone does.
func newRepoThatKnowsItsDefault(t *testing.T, maxConcurrency string, agent *turnScriptAgent) *safetyNetRepo {
	t.Helper()
	r := newSafetyNetRepo(t, maxConcurrency, agent)
	r.git(r.repo, "remote", "set-head", "origin", "main")
	return r
}

// commitAndPush is an agent that commits a file and pushes its branch itself, as the rules ask. Git dates a
// commit to the second, and a real agent commits seconds after its job began: the commit is dated a second on.
func commitAndPush(t *testing.T, r *safetyNetRepo, name string) func(dir string) {
	return func(dir string) {
		writeIn(t, name)(dir)
		r.git(dir, "add", name)
		commit := exec.Command("git", "commit", "-q", "-m", "agent: "+name)
		commit.Dir = dir
		commit.Env = append(os.Environ(), "GIT_COMMITTER_DATE="+time.Now().Add(time.Second).Format(time.RFC3339))
		if out, err := commit.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		r.git(dir, "push", "-q", "-u", "origin", "HEAD")
	}
}

// restartFromStateFile is nairid starting again: the jobs are read back from the state file.
func restartFromStateFile(t *testing.T, r *safetyNetRepo, statePath string) {
	t.Helper()
	restored, _, err := RestoreAppState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	restored.SetRepositoryContext(r.handler.appState.GetRepositoryContext())
	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return r.repo })
	r.handler.appState, r.handler.gitUseCase = restored, usecases.NewGitUseCase(gitClient, restored)
}

func workSavedLine(branch string) string {
	return "Work saved on branch " + branch + ". No PR is open."
}

// The agent pushed its work and opened no PR. The thread is told once where the work is: not again while
// nothing changed, not after a restart, and not when the agent pushes more to the same branch without a PR.
// GitHub is asked nothing more than before.
func TestAnAgentThatPushedButOpenedNoPRGetsTheWorkSavedLineOnce(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			var statePath string
			t.Cleanup(models.SetAfterPersistForTest(func(path string) { statePath = path }))
			agent := &turnScriptAgent{}
			r := newRepoThatKnowsItsDefault(t, setup.maxConcurrency, agent)
			agent.turns = []func(string){commitAndPush(t, r, "fix.txt"), func(string) {}, func(string) {}, commitAndPush(t, r, "more.txt")}

			first := r.start("j1", "cmsg_1", models.AgentModeExecute)
			branch := r.job("j1").BranchName
			second := r.reply("j1", "cmsg_2")
			restartFromStateFile(t, r, statePath)
			third := r.reply("j1", "cmsg_3")
			fourth := r.reply("j1", "cmsg_4")

			if want := workSavedLine(branch); len(first) != 1 || first[0] != want {
				t.Errorf("turn 1 notices %q, want only %q", first, want)
			}
			if len(second) != 0 || len(third) != 0 {
				t.Errorf("nothing new: notices %q, after a restart %q; want none", second, third)
			}
			if !r.remoteHas(branch, "more.txt") || len(fourth) != 0 {
				t.Errorf("more commits pushed to %s and still no PR: notices %q, want none", branch, fourth)
			}
			calls := r.ghCalls()
			if open, all := strings.Count(calls, "--state=open"), strings.Count(calls, "\n"); open != 4 || all != 7 {
				t.Errorf("gh calls in 4 turns: %d open-PR lookups and %d in all, want 4 and 7:\n%s", open, all, calls)
			}
		})
	}
}

// In secure mode the line is the plain one: the agent did push by itself. The secure-mode text still comes
// with the first save nairid makes.
func TestInSecureModeAnAgentThatPushedButOpenedNoPRGetsThePlainLine(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newRepoThatKnowsItsDefault(t, "1", agent)
	r.handler.SetSecureMode(true)
	agent.turns = []func(string){commitAndPush(t, r, "fix.txt"), writeIn(t, "left.txt")}

	first := r.start("j1", "cmsg_1", models.AgentModeExecute)
	second := r.reply("j1", "cmsg_2")

	branch := r.job("j1").BranchName
	if want := workSavedLine(branch); len(first) != 1 || first[0] != want {
		t.Errorf("turn 1 notices %q, want only %q", first, want)
	}
	explained := workSavedLine(branch) + " This agent runs in secure mode, so it cannot push or open PRs by itself. How to allow it: https://nairi.ai/docs/help/secure-mode-pull-requests"
	if len(second) != 1 || second[0] != explained {
		t.Errorf("turn 2, saved by nairid: notices %q, want %q", second, explained)
	}
}

// Without an open PR, the line needs work of this job on GitHub that nairid did not push in this turn.
func TestNoWorkSavedLineWithoutWorkOfTheJobOnGitHub(t *testing.T) {
	const card = "Agent opened a [pull request](https://github.com/acme/api/pull/41)"
	cases := []struct {
		name string
		mode models.AgentMode
		turn func(t *testing.T, r *safetyNetRepo, dir string)
		want func(branch string) []string
	}{
		{
			name: "the agent pushed and opened a PR",
			turn: func(t *testing.T, r *safetyNetRepo, dir string) {
				commitAndPush(t, r, "fix.txt")(dir)
				openPRNow(r, "41")
			},
			want: func(string) []string { return []string{card} },
		},
		{
			name: "a turn that only answered",
			turn: func(*testing.T, *safetyNetRepo, string) {},
		},
		{
			name: "a pushed branch with nothing ahead of the default branch",
			turn: func(_ *testing.T, r *safetyNetRepo, dir string) { r.git(dir, "push", "-q", "-u", "origin", "HEAD") },
		},
		{
			name: "a person's branch the agent only looked at",
			turn: func(_ *testing.T, r *safetyNetRepo, dir string) { r.git(dir, "checkout", "-q", "theirs") },
		},
		{
			name: "the safety net pushed what the agent left",
			turn: func(t *testing.T, r *safetyNetRepo, dir string) {
				commitAndPush(t, r, "fix.txt")(dir)
				writeIn(t, "left.txt")(dir)
			},
			want: func(branch string) []string { return []string{workSavedLine(branch)} },
		},
		{
			name: "a look-only job",
			mode: models.AgentModeAsk,
			turn: func(t *testing.T, r *safetyNetRepo, dir string) { commitAndPush(t, r, "fix.txt")(dir) },
			want: func(branch string) []string {
				return []string{"This is a look-only job, but the agent made a commit on branch " + branch + " and pushed it."}
			},
		},
	}
	for _, setup := range safetyNetSetups {
		for _, c := range cases {
			t.Run(setup.name+", "+c.name, func(t *testing.T) {
				agent := &turnScriptAgent{}
				r := newRepoThatKnowsItsDefault(t, setup.maxConcurrency, agent)
				pushOldBranchOfAPerson(t, r, "theirs")
				agent.turns = []func(string){func(dir string) { c.turn(t, r, dir) }}

				notices := r.start("j1", "cmsg_1", cmp.Or(c.mode, models.AgentModeExecute))

				var want []string
				if c.want != nil {
					want = c.want(r.job("j1").BranchName)
				}
				if strings.Join(notices, "|") != strings.Join(want, "|") {
					t.Errorf("notices %q, want %q", notices, want)
				}
			})
		}
	}
}

// pushOldBranchOfAPerson puts a branch on GitHub with a commit a person made long before the job.
func pushOldBranchOfAPerson(t *testing.T, r *safetyNetRepo, branch string) {
	t.Helper()
	person := t.TempDir()
	r.git(person, "clone", "-q", r.remote, ".")
	r.git(person, "checkout", "-q", "-b", branch)
	writeText(t, person, "theirs.txt", "theirs\n")
	r.git(person, "add", "theirs.txt")
	commit := exec.Command("git", "commit", "-q", "-m", "a person's commit")
	commit.Dir = person
	commit.Env = append(os.Environ(), "GIT_AUTHOR_DATE=2020-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2020-01-01T00:00:00Z")
	if out, err := commit.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	r.git(person, "push", "-q", "origin", branch)
	r.git(r.repo, "fetch", "-q", "origin")
}

// After the safety net told the thread where the work is, the agent pushing more to that branch itself
// brings no second line.
func TestAfterTheSafetyNetsLineAPushByTheAgentBringsNoSecondLine(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newRepoThatKnowsItsDefault(t, setup.maxConcurrency, agent)
			agent.turns = []func(string){writeIn(t, "left.txt"), commitAndPush(t, r, "fix.txt")}

			first := r.start("j1", "cmsg_1", models.AgentModeExecute)
			second := r.reply("j1", "cmsg_2")

			if want := workSavedLine(r.job("j1").BranchName); len(first) != 1 || first[0] != want || len(second) != 0 {
				t.Errorf("notices %q then %q, want %q then none", first, second, want)
			}
		})
	}
}

// A PR lookup that fails says nothing nairid has not seen, and marks nothing as told: the next turn whose
// lookup works tells the thread.
func TestAFailedPRLookupSaysNothingAndTheNextWorkingOneTells(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newRepoThatKnowsItsDefault(t, setup.maxConcurrency, agent)
			fails := filepath.Join(r.ghDir, "open-lookup-fails")
			script := "#!/bin/sh\necho \"$*\" >> '" + filepath.Join(r.ghDir, "calls") + "'\n" +
				"case \"$*\" in *--state=open*) if [ -f '" + fails + "' ]; then\n" +
				"  echo 'To get started with GitHub CLI, please run:  gh auth login' >&2; exit 4; fi ;; esac\n" +
				"case \"$1 $2\" in \"pr list\") cat '" + filepath.Join(r.ghDir, "prs.json") + "' ;; esac\n"
			testsupport.WriteScript(t, filepath.Join(r.ghDir, "gh"), script)
			agent.turns = []func(string){commitAndPush(t, r, "fix.txt"), func(string) {}, func(string) {}}
			mark(t, fails)

			first := r.start("j1", "cmsg_1", models.AgentModeExecute)
			if err := os.Remove(fails); err != nil {
				t.Fatal(err)
			}
			second := r.reply("j1", "cmsg_2")
			third := r.reply("j1", "cmsg_3")

			if len(first) != 0 {
				t.Errorf("turn 1, the lookup failed: notices %q, want none", first)
			}
			if want := workSavedLine(r.job("j1").BranchName); len(second) != 1 || second[0] != want || len(third) != 0 {
				t.Errorf("turns 2 and 3, the lookup works: notices %q then %q, want %q once", second, third, want)
			}
		})
	}
}

// A job whose PR was merged or closed keeps the rules it had: work the agent pushes on its fresh branch
// without a new PR brings no line.
func TestAJobWhosePRWasMergedOrClosedGetsNoWorkSavedLine(t *testing.T) {
	for _, setup := range safetyNetSetups {
		for _, state := range []string{"MERGED", "CLOSED"} {
			t.Run(setup.name+", "+state, func(t *testing.T) {
				r := newFreshBranchRepo(t, setup.maxConcurrency)
				r.git(r.repo, "remote", "set-head", "origin", "main")
				r.agent.turns = []func(string){
					func(dir string) { commitAndPush(t, r.safetyNetRepo, "fix.txt")(dir); openPRNow(r.safetyNetRepo, "41") },
					commitAndPush(t, r.safetyNetRepo, "next.txt"),
				}
				r.start("j1", "cmsg_1", models.AgentModeExecute)
				old := r.job("j1").BranchName
				if state == "MERGED" {
					r.advanceMain(old)
				}
				r.openPRs(`[]`)
				r.prsOfBranch(pullRequestsOfBranch(41, state))

				notices := r.reply("j1", "cmsg_2")

				if fresh := r.job("j1").BranchName; fresh == old || !r.remoteHas(fresh, "next.txt") {
					t.Fatalf("the agent's work is not on a fresh branch on GitHub: %q, old %q", fresh, old)
				}
				if len(notices) != 0 {
					t.Errorf("notices %q, want none", notices)
				}
			})
		}
	}
}

// The turn in which the agent pushes and opens its PR runs the same gh and git commands as before, and
// gets the same one card.
func TestAnOrdinaryTurnAsksNothingMoreThanBefore(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newRepoThatKnowsItsDefault(t, setup.maxConcurrency, agent)
			agent.turns = []func(string){func(dir string) { commitAndPush(t, r, "fix.txt")(dir); openPRNow(r, "41") }}
			gitCalls := filepath.Join(t.TempDir(), "git-calls")
			gitWrapper(t, "echo \"$*\" >> '"+gitCalls+"'")

			notices := r.start("j1", "cmsg_1", models.AgentModeExecute)

			branch := r.job("j1").BranchName
			if want := "Agent opened a [pull request](https://github.com/acme/api/pull/41)"; len(notices) != 1 || notices[0] != want {
				t.Errorf("notices %q, want only %q", notices, want)
			}
			if want := "pr list --head=" + branch + " --state=open --json=number,url,createdAt,isCrossRepository\n"; r.ghCalls() != want {
				t.Errorf("gh calls %q, want only %q", r.ghCalls(), want)
			}
			if ran, _ := os.ReadFile(gitCalls); strings.Contains(string(ran), "--max-age") {
				t.Errorf("git was asked about the branch's commits after the PR was found:\n%s", ran)
			}
		})
	}
}
