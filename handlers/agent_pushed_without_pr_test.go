package handlers

import (
	"cmp"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"nairid/clients"
	"nairid/internal/testsupport"
	"nairid/models"
	"nairid/services"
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

// failOpenLookups makes gh fail the open-PR lookup, as when it is not logged in, while the returned file exists.
func failOpenLookups(t *testing.T, r *safetyNetRepo) string {
	t.Helper()
	fails := filepath.Join(r.ghDir, "open-lookup-fails")
	script := "#!/bin/sh\necho \"$*\" >> '" + filepath.Join(r.ghDir, "calls") + "'\n" +
		"case \"$*\" in *--state=open*) if [ -f '" + fails + "' ]; then\n" +
		"  echo 'To get started with GitHub CLI, please run:  gh auth login' >&2; exit 4; fi ;; esac\n" +
		"case \"$1 $2\" in \"pr list\") cat '" + filepath.Join(r.ghDir, "prs.json") + "' ;; esac\n"
	testsupport.WriteScript(t, filepath.Join(r.ghDir, "gh"), script)
	mark(t, fails)
	return fails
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
			var toldDuringTurn2 string
			agent.turns = []func(string){
				commitAndPush(t, r, "fix.txt"),
				func(string) { toldDuringTurn2 = r.job("j1").WorkSavedTold },
				func(string) {},
				commitAndPush(t, r, "more.txt"),
			}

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
			if toldDuringTurn2 != branch {
				t.Errorf("while turn 2 ran, the job was stored as told about %q, want %q", toldDuringTurn2, branch)
			}
			if !r.remoteHas(branch, "more.txt") || len(fourth) != 0 {
				t.Errorf("more commits pushed to %s and still no PR: notices %q, want none", branch, fourth)
			}
			calls := r.ghCalls()
			anyState := "pr list --head=" + branch + " --state=all --json=number,isCrossRepository"
			if open, checks, all := strings.Count(calls, "--state=open"), strings.Count(calls, anyState), strings.Count(calls, "\n"); open != 4 || checks != 1 || all != 8 {
				t.Errorf("gh calls in 4 turns: %d open-PR lookups, %d checks before the line and %d in all, want 4, 1 and 8:\n%s", open, checks, all, calls)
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
	pushBranchOfAPerson(t, r, branch, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
}

// pushBranchOfAPerson puts a branch on GitHub with a commit a person made at committed, and lets the agent's
// clone see it.
func pushBranchOfAPerson(t *testing.T, r *safetyNetRepo, branch string, committed time.Time) {
	t.Helper()
	person := t.TempDir()
	r.git(person, "clone", "-q", r.remote, ".")
	r.git(person, "checkout", "-q", "-b", branch)
	writeText(t, person, "theirs.txt", "theirs\n")
	r.git(person, "add", "theirs.txt")
	date := committed.UTC().Format(time.RFC3339)
	commit := exec.Command("git", "commit", "-q", "-m", "a person's commit")
	commit.Dir = person
	commit.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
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
			fails := failOpenLookups(t, r)
			agent.turns = []func(string){commitAndPush(t, r, "fix.txt"), func(string) {}, func(string) {}}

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

// The agent opened a PR and merged it in the same turn, and GitHub may have deleted the branch. The work is
// not on a branch without a PR, so the thread is not told it is.
func TestAPRMergedInTheSameTurnBringsNoWorkSavedLine(t *testing.T) {
	for _, setup := range safetyNetSetups {
		for _, deleted := range []bool{true, false} {
			t.Run(setup.name+", branch deleted "+strconv.FormatBool(deleted), func(t *testing.T) {
				r := newFreshBranchRepo(t, setup.maxConcurrency)
				r.git(r.repo, "remote", "set-head", "origin", "main")
				r.agent.turns = []func(string){func(dir string) {
					commitAndPush(t, r.safetyNetRepo, "fix.txt")(dir)
					branch := r.git(dir, "branch", "--show-current")
					r.advanceMain(branch)
					r.prsOfBranch(pullRequestsOfBranch(41, "MERGED"))
					if deleted {
						r.git(r.remote, "update-ref", "-d", "refs/heads/"+branch)
					}
				}}

				if notices := r.start("j1", "cmsg_1", models.AgentModeExecute); len(notices) != 0 {
					t.Errorf("notices %q, want none", notices)
				}
			})
		}
	}
}

// The line is for the job's own branch, and only while the folder is on it: not for a person's branch the
// agent only looked at, also one pushed after the job began, and not while the folder is on the default branch.
func TestNoWorkSavedLineOffTheJobsOwnBranch(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name+", a person's branch pushed after the job began", func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newRepoThatKnowsItsDefault(t, setup.maxConcurrency, agent)
			agent.turns = []func(string){func(dir string) {
				pushBranchOfAPerson(t, r, "theirs", time.Now().Add(time.Second))
				r.git(dir, "checkout", "-q", "theirs")
			}}

			if notices := r.start("j1", "cmsg_1", models.AgentModeExecute); len(notices) != 0 {
				t.Errorf("notices %q, want none", notices)
			}
		})
		t.Run(setup.name+", the folder on the default branch", func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newRepoThatKnowsItsDefault(t, setup.maxConcurrency, agent)
			fails := failOpenLookups(t, r)
			agent.turns = []func(string){
				commitAndPush(t, r, "fix.txt"),
				func(dir string) { r.git(dir, "checkout", "-q", "--ignore-other-worktrees", "main") },
			}

			first := r.start("j1", "cmsg_1", models.AgentModeExecute)
			if err := os.Remove(fails); err != nil {
				t.Fatal(err)
			}
			second := r.reply("j1", "cmsg_2")

			if len(first) != 0 || len(second) != 0 {
				t.Errorf("notices %q then %q, want none", first, second)
			}
		})
	}
}

// One job at a time: an older job's agent only looks at the branch a newer job pushed. That work is not the
// older job's, and its thread is not told about it.
func TestNoWorkSavedLineForAnotherJobsBranch(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newRepoThatKnowsItsDefault(t, "1", agent)
	var newerBranch string
	agent.turns = []func(string){
		func(string) {},
		commitAndPush(t, r, "b.txt"),
		func(dir string) { r.git(dir, "checkout", "-q", newerBranch) },
	}
	r.start("jA", "cmsg_a1", models.AgentModeExecute)
	r.start("jB", "cmsg_b1", models.AgentModeExecute)
	newerBranch = r.job("jB").BranchName

	if notices := r.reply("jA", "cmsg_a2"); len(notices) != 0 {
		t.Errorf("the older job's thread was told %q, want nothing", notices)
	}
}

// The job's branch changed on GitHub after the clone last saw it, or is gone: the folder's work may not be on
// GitHub, so the line is not posted.
func TestNoWorkSavedLineWhenGitHubsBranchIsNotTheFolders(t *testing.T) {
	changes := []struct {
		name   string
		change func(r *safetyNetRepo, branch string)
	}{
		{"deleted on GitHub", func(r *safetyNetRepo, branch string) { r.git(r.remote, "update-ref", "-d", "refs/heads/"+branch) }},
		{"moved on GitHub", func(r *safetyNetRepo, branch string) {
			person := r.t.TempDir()
			r.git(person, "clone", "-q", "--branch", branch, r.remote, ".")
			commitIn(r.t, r.git, "theirs.txt")(person)
			r.git(person, "push", "-q", "origin", branch)
		}},
	}
	for _, setup := range safetyNetSetups {
		for _, c := range changes {
			t.Run(setup.name+", "+c.name, func(t *testing.T) {
				agent := &turnScriptAgent{}
				r := newRepoThatKnowsItsDefault(t, setup.maxConcurrency, agent)
				fails := failOpenLookups(t, r)
				agent.turns = []func(string){commitAndPush(t, r, "fix.txt"), func(string) { c.change(r, r.job("j1").BranchName) }}

				first := r.start("j1", "cmsg_1", models.AgentModeExecute)
				if err := os.Remove(fails); err != nil {
					t.Fatal(err)
				}
				second := r.reply("j1", "cmsg_2")

				if len(first) != 0 || len(second) != 0 {
					t.Errorf("notices %q then %q, want none", first, second)
				}
			})
		}
	}
}

// When GitHub cannot be asked before the line, nothing is posted and nothing is marked as told: the next turn
// whose checks work tells the thread, once.
func TestWhenTheChecksBeforeTheLineFailNothingIsPostedOrMarked(t *testing.T) {
	failures := []struct {
		name string
		fail func(r *freshBranchRepo, dir string) (undo func())
	}{
		{"git ls-remote fails", func(r *freshBranchRepo, dir string) func() {
			url := r.git(dir, "remote", "get-url", "origin")
			r.git(dir, "remote", "set-url", "origin", filepath.Join(r.ghDir, "gone"))
			return func() { r.git(r.repo, "remote", "set-url", "origin", url) }
		}},
		{"gh fails", func(r *freshBranchRepo, _ string) func() {
			r.ghFails()
			return func() { _ = os.Remove(filepath.Join(r.ghDir, "gh-fails")) }
		}},
	}
	for _, setup := range safetyNetSetups {
		for _, f := range failures {
			t.Run(setup.name+", "+f.name, func(t *testing.T) {
				r := newFreshBranchRepo(t, setup.maxConcurrency)
				r.git(r.repo, "remote", "set-head", "origin", "main")
				var undo func()
				r.agent.turns = []func(string){
					func(dir string) { commitAndPush(t, r.safetyNetRepo, "fix.txt")(dir); undo = f.fail(r, dir) },
					func(string) {},
					func(string) {},
				}

				first := r.start("j1", "cmsg_1", models.AgentModeExecute)
				told := r.job("j1").WorkSavedTold
				undo()
				second := r.reply("j1", "cmsg_2")
				third := r.reply("j1", "cmsg_3")

				if len(first) != 0 || told != "" {
					t.Errorf("turn 1, GitHub could not be asked: notices %q, stored as told about %q; want none", first, told)
				}
				if want := workSavedLine(r.job("j1").BranchName); len(second) != 1 || second[0] != want || len(third) != 0 {
					t.Errorf("turns 2 and 3: notices %q then %q, want %q once", second, third, want)
				}
			})
		}
	}
}

// The line comes once for the job's branch, also when the agent pushed another branch in between.
func TestTheWorkSavedLineIsNotRepeatedAfterAnotherBranch(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newRepoThatKnowsItsDefault(t, setup.maxConcurrency, agent)
			agent.turns = []func(string){
				commitAndPush(t, r, "fix.txt"),
				func(dir string) {
					r.git(dir, "checkout", "-q", "-b", "docs/other")
					commitAndPush(t, r, "docs.txt")(dir)
				},
				func(string) {},
			}

			first := r.start("j1", "cmsg_1", models.AgentModeExecute)
			branch := r.job("j1").BranchName
			second := r.reply("j1", "cmsg_2")
			third := r.reply("j1", "cmsg_3")

			if want := workSavedLine(branch); len(first) != 1 || first[0] != want || len(second) != 0 || len(third) != 0 {
				t.Errorf("notices %q, %q, %q; want only %q in turn 1", first, second, third, want)
			}
		})
	}
}

// failingRepliesAgent is a turnScriptAgent whose follow-up turns fail after doing what they say.
type failingRepliesAgent struct{ *turnScriptAgent }

func (a *failingRepliesAgent) ContinueConversationWithProgress(
	ctx context.Context, sessionID, prompt, systemPrompt, workDir, effort string, timeout time.Duration, outboundDir string, progress services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	_, _ = a.turnScriptAgent.ContinueConversationWithProgress(ctx, sessionID, prompt, systemPrompt, workDir, effort, timeout, outboundDir, progress)
	return nil, errors.New("the tool stopped")
}

// A follow-up turn that fails keeps the branch the thread was told about: no second line.
func TestAFailedTurnKeepsTheBranchTheLineWasToldFor(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			script := &turnScriptAgent{}
			r := newRepoThatKnowsItsDefault(t, setup.maxConcurrency, script)
			r.handler.claudeService = &failingRepliesAgent{script}
			script.turns = []func(string){commitAndPush(t, r, "fix.txt"), func(string) {}}

			first := r.start("j1", "cmsg_1", models.AgentModeExecute)
			branch := r.job("j1").BranchName
			if err := r.handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_2")); err == nil {
				t.Fatal("want the follow-up turn to fail")
			}
			second := r.noticesOf("cmsg_2")

			if want := workSavedLine(branch); len(first) != 1 || first[0] != want || slices.Contains(second, want) {
				t.Errorf("notices %q then %q, want %q in turn 1 only", first, second, want)
			}
			if told := r.job("j1").WorkSavedTold; told != branch {
				t.Errorf("after the failed turn the job is stored as told about %q, want %q", told, branch)
			}
		})
	}
}
