package handlers

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nairid/clients"
	"nairid/core"
	"nairid/models"
	"nairid/usecases"
)

const lookOnlyWarningOf = "This is a look-only job, but the agent "

func lookOnlyWarnings(notices []string) []string {
	var warnings []string
	for _, notice := range notices {
		if strings.HasPrefix(notice, lookOnlyWarningStart) {
			warnings = append(warnings, notice)
		}
	}
	return warnings
}

func prCreatedAt(r *safetyNetRepo, at time.Time) {
	r.openPRs(`[{"number":41,"url":"https://github.com/acme/api/pull/41","createdAt":"` + at.UTC().Format(time.RFC3339) + `","isCrossRepository":false}]`)
}

func prLookupsOf(r *safetyNetRepo) int { return strings.Count(r.ghCalls(), "pr list") }

// A look-only job's second turn does each thing; the thread gets one plain message, with no link.
func TestALookOnlyTurnThatCommitsPushesOrOpensAPRIsToldOnce(t *testing.T) {
	type turn struct {
		pushFirst bool // the first turn pushes the job's branch
		act       func(r *safetyNetRepo) func(dir string)
		want      string // after "This is a look-only job, but the agent "; %s is the job's branch
		ghLookups int
	}
	push := func(r *safetyNetRepo) func(string) {
		return func(dir string) { r.git(dir, "push", "-q", "-u", "origin", "HEAD") }
	}
	commit := func(r *safetyNetRepo) func(string) { return commitIn(t, r.git, "look.txt") }
	cases := map[string]turn{
		"a commit": {act: commit, want: "made a commit on branch %s.", ghLookups: 0},
		"a commit and a push": {act: func(r *safetyNetRepo) func(string) {
			return func(dir string) { commit(r)(dir); push(r)(dir) }
		}, want: "made a commit on branch %s and pushed it.", ghLookups: 1},
		"a commit, a push and a PR": {act: func(r *safetyNetRepo) func(string) {
			return func(dir string) { commit(r)(dir); push(r)(dir); prCreatedAt(r, time.Now()) }
		}, want: "made a commit on branch %s and pushed it and opened a pull request.", ghLookups: 1},
		"a push only": {act: push, want: "pushed branch %s.", ghLookups: 1},
		"a commit on no branch": {act: func(r *safetyNetRepo) func(string) {
			return func(dir string) { r.git(dir, "checkout", "-q", "--detach"); commit(r)(dir) }
		}, want: "made a commit.", ghLookups: 0},
		"a push to a branch with an older PR": {act: func(r *safetyNetRepo) func(string) {
			return func(dir string) { prCreatedAt(r, time.Now().Add(-time.Hour)); push(r)(dir) }
		}, want: "pushed branch %s.", ghLookups: 1},
		"a PR for the branch it pushed in its first turn": {pushFirst: true, act: func(r *safetyNetRepo) func(string) {
			return func(string) { prCreatedAt(r, time.Now()) }
		}, want: "opened a pull request.", ghLookups: 1},
	}
	for _, setup := range safetyNetSetups {
		for name, c := range cases {
			t.Run(setup.name+", "+name, func(t *testing.T) {
				agent := &turnScriptAgent{}
				r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
				first := func(string) {}
				if c.pushFirst {
					first = push(r)
				}
				agent.turns = []func(string){first, c.act(r)}
				r.start("j1", "cmsg_1", models.AgentModeAsk)
				lookupsBefore := prLookupsOf(r)

				notices := r.reply("j1", "cmsg_2")

				want := lookOnlyWarningOf + strings.ReplaceAll(c.want, "%s", r.job("j1").BranchName)
				if got := lookOnlyWarnings(notices); len(got) != 1 || got[0] != want {
					t.Errorf("warnings %q, want %q", got, want)
				}
				if got := prLookupsOf(r) - lookupsBefore; got != c.ghLookups {
					t.Errorf("%d PR lookups, want %d", got, c.ghLookups)
				}
			})
		}
	}
}

// A branch name that is not a plain git name is not shown.
func TestTheLookOnlyWarningNamesOnlyAPlainBranch(t *testing.T) {
	for branch, want := range map[string]string{
		"nairid/fix-1.2_b": "This is a look-only job, but the agent made a commit on branch nairid/fix-1.2_b and pushed it.",
		"fix <@U123>":      "This is a look-only job, but the agent made a commit on another branch and pushed it.",
		"fix`x`":           "This is a look-only job, but the agent made a commit on another branch and pushed it.",
	} {
		turn := usecases.LookOnlyTurn{LookOnlyChanges: clients.LookOnlyChanges{Committed: true, CommitBranch: branch, Pushed: []string{branch}}}
		if got := lookOnlyWarning(turn); got != want {
			t.Errorf("%q: got %q, want %q", branch, got, want)
		}
	}
	pushed := usecases.LookOnlyTurn{LookOnlyChanges: clients.LookOnlyChanges{Pushed: []string{"fix <@U123>"}}, OpenedPR: true}
	if got, want := lookOnlyWarning(pushed), "This is a look-only job, but the agent pushed another branch and opened a pull request."; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A look-only turn that reads, or reviews a colleague's branch by fetching and checking it out, gives
// no warning and asks GitHub nothing.
func TestALookOnlyTurnThatOnlyReadsOrChecksOutABranchIsNotWarned(t *testing.T) {
	colleaguePushes := func(r *safetyNetRepo, committedAt time.Time) {
		colleague := t.TempDir()
		r.git(colleague, "clone", "-q", r.remote, ".")
		r.git(colleague, "checkout", "-q", "-b", "feature")
		writeIn(t, "feature.txt")(colleague)
		r.git(colleague, "add", "feature.txt")
		commit := exec.Command("git", "commit", "-q", "-m", "a colleague's change")
		commit.Dir, commit.Env = colleague, append(os.Environ(), "GIT_COMMITTER_DATE="+committedAt.Format(time.RFC3339))
		if out, err := commit.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		r.git(colleague, "push", "-q", "origin", "feature")
	}
	review := func(r *safetyNetRepo, dir string) {
		r.git(dir, "fetch", "-q", "origin", "feature:refs/remotes/origin/feature")
		r.git(dir, "checkout", "-q", "-b", "review-feature", "origin/feature")
	}
	cases := map[string]struct {
		beforeTurn func(r *safetyNetRepo)
		turn       func(r *safetyNetRepo) func(dir string)
	}{
		"reads": {turn: func(*safetyNetRepo) func(string) { return func(string) {} }},
		"fetches a colleague's branch pushed during the turn and checks it out": {turn: func(r *safetyNetRepo) func(string) {
			return func(dir string) { colleaguePushes(r, time.Now().Add(-time.Hour)); review(r, dir) }
		}},
		"checks out a colleague's branch fetched before the turn, from a clock that runs ahead": {
			beforeTurn: func(r *safetyNetRepo) {
				colleaguePushes(r, time.Now().Add(time.Hour))
				r.git(r.repo, "fetch", "-q", "origin", "feature:refs/remotes/origin/feature")
			},
			turn: func(r *safetyNetRepo) func(string) { return func(dir string) { review(r, dir) } },
		},
	}
	for _, setup := range safetyNetSetups {
		for name, c := range cases {
			t.Run(setup.name+", "+name, func(t *testing.T) {
				agent := &turnScriptAgent{}
				r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
				agent.turns = []func(string){func(string) {}, c.turn(r)}
				r.start("j1", "cmsg_1", models.AgentModeAsk)
				if c.beforeTurn != nil {
					c.beforeTurn(r)
				}

				notices := r.reply("j1", "cmsg_2")

				if got := lookOnlyWarnings(notices); len(got) != 0 {
					t.Errorf("warnings %q, want none", got)
				}
				if calls := r.ghCalls(); calls != "" {
					t.Errorf("gh was called: %q", calls)
				}
			})
		}
	}
}

// Another job's push while a look-only turn runs is not the look-only job's.
func TestAnotherJobsPushIsNotTheLookOnlyJobs(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			otherJob := func(string) {
				commit := r.git(r.repo, "commit-tree", "-p", "HEAD", "-m", "another job", "HEAD^{tree}")
				r.git(r.repo, "push", "-q", "origin", commit+":refs/heads/nairid/other-job-20261203-120000")
			}
			agent.turns = []func(string){func(string) {}, otherJob}
			r.start("j1", "cmsg_1", models.AgentModeAsk)

			if got := lookOnlyWarnings(r.reply("j1", "cmsg_2")); len(got) != 0 {
				t.Errorf("warnings %q, want none", got)
			}
		})
	}
}

// The warning comes also after a Stop, a timeout and a failed turn.
func TestALookOnlyTurnThatEndsEarlyIsStillWarned(t *testing.T) {
	want := func(r *safetyNetRepo) string {
		return lookOnlyWarningOf + "made a commit on branch " + r.job("j1").BranchName + "."
	}
	for _, setup := range safetyNetSetups {
		t.Run(setup.name+", stopped", func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			agent.turns = []func(string){func(string) {}, func(dir string) { commitIn(t, r.git, "look.txt")(dir); stop() }}
			r.start("j1", "cmsg_1", models.AgentModeAsk)

			err := r.handler.handleUserMessage(ctx, followUpTo("j1", "cmsg_2"))

			if _, stopped := core.IsTurnStopped(err); !stopped {
				t.Fatalf("the turn was not stopped: %v", err)
			}
			if got := lookOnlyWarnings(r.noticesOf("cmsg_2")); len(got) != 1 || got[0] != want(r) {
				t.Errorf("warnings %q, want %q", got, want(r))
			}
		})
		for name, failure := range map[string]error{
			"timed out": &core.ErrSessionTimeout{Timeout: time.Hour, Err: errors.New("signal: killed"), SessionID: "session-1"},
			"failed":    errors.New("claude exited"),
		} {
			t.Run(setup.name+", "+name, func(t *testing.T) {
				agent := &turnScriptAgent{failFirstTurn: failure}
				r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
				agent.turns = []func(string){commitIn(t, r.git, "look.txt")}
				msg := startOf("j1", "cmsg_1")
				payload := msg.Payload.(models.StartConversationPayload)
				payload.Mode = models.AgentModeAsk
				msg.Payload = payload

				if err := r.handler.handleStartConversation(context.Background(), msg); err == nil {
					t.Fatal("the turn did not fail")
				}

				if got := lookOnlyWarnings(r.noticesOf("cmsg_1")); len(got) != 1 || got[0] != want(r) {
					t.Errorf("warnings %q, want %q", got, want(r))
				}
			})
		}
	}
}

// Jobs that may change code, and jobs without a repository, are not noted.
func TestOnlyALookOnlyJobWithARepositoryIsNoted(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	for _, mode := range mayChangeCodeModes {
		r.handler.markLookOnlyFolder("j1", mode, "")
		if _, noted := r.handler.lookOnlyMarks.Load("j1"); noted {
			t.Errorf("a job in mode %q was noted", mode)
		}
	}
	r.handler.appState.SetRepositoryContext(&models.RepositoryContext{IsRepoMode: false})
	r.handler.markLookOnlyFolder("j1", models.AgentModeAsk, "")
	if _, noted := r.handler.lookOnlyMarks.Load("j1"); noted {
		t.Errorf("a job without a repository was noted")
	}
}

// Noting the folder before a turn runs only git commands that read, none that reach origin, and no gh.
func TestNotingTheFolderOnlyReads(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			r.start("j1", "cmsg_1", models.AgentModeAsk)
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

			r.handler.markLookOnlyFolder("j1", models.AgentModeAsk, r.job("j1").WorktreePath)

			if _, noted := r.handler.lookOnlyMarks.Load("j1"); !noted {
				t.Fatal("the folder was not noted")
			}
			logged, _ := os.ReadFile(calls)
			for _, call := range strings.Split(strings.TrimSpace(string(logged)), "\n") {
				if !strings.HasPrefix(call, "rev-parse ") && !strings.HasPrefix(call, "reflog show ") && !strings.HasPrefix(call, "for-each-ref ") {
					t.Errorf("git %s", call)
				}
			}
			if calls := r.ghCalls(); calls != "" {
				t.Errorf("gh was called: %q", calls)
			}
		})
	}
}

// A look-only job's commit on the local default branch is told, and kept when the next job resets
// that branch (one job at a time: a job folder cannot check out the default branch).
func TestALookOnlyCommitOnTheDefaultBranchIsToldAndKept(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	var commit string
	agent.turns = []func(string){func(dir string) {
		r.git(dir, "checkout", "-q", "main")
		commitIn(t, r.git, "look.txt")(dir)
		commit = r.git(dir, "rev-parse", "HEAD")
	}, func(string) {}}

	notices := r.start("j1", "cmsg_1", models.AgentModeAsk)
	r.start("j2", "cmsg_2", models.AgentModeExecute)

	if got, want := lookOnlyWarnings(notices), lookOnlyWarningOf+"made a commit on branch main."; len(got) != 1 || got[0] != want {
		t.Errorf("warnings %q, want %q", got, want)
	}
	if kept := r.git(r.repo, "for-each-ref", "--contains", commit, "--format=%(refname)", "refs/nairid/kept/"); kept == "" {
		t.Errorf("the commit is not kept under refs/nairid/kept/")
	}
}

// colleagueCommitsNow puts a commit made now on branch on GitHub, as a merge or a push there does.
func colleagueCommitsNow(t *testing.T, r *safetyNetRepo, branch string) string {
	t.Helper()
	colleague := t.TempDir()
	r.git(colleague, "clone", "-q", r.remote, ".")
	if !gitSucceeds(colleague, "checkout", "-q", branch) {
		r.git(colleague, "checkout", "-q", "-b", branch)
	}
	commitIn(t, r.git, branch+"-colleague.txt")(colleague)
	r.git(colleague, "push", "-q", "origin", branch)
	return r.git(colleague, "rev-parse", "HEAD")
}

func lookOnlyTurnWarnings(t *testing.T, maxConcurrency string, turn func(r *safetyNetRepo, dir string)) (warnings []string, branch string) {
	t.Helper()
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, maxConcurrency, agent)
	agent.turns = []func(string){func(string) {}, func(dir string) { turn(r, dir) }}
	r.start("j1", "cmsg_1", models.AgentModeAsk)
	return lookOnlyWarnings(r.reply("j1", "cmsg_2")), r.job("j1").BranchName
}

// Moving the folder to commits made elsewhere during the turn, by a pull, a checkout of a fetched
// branch or a PR's checkout, is not a commit of the agent. A commit after the pull is.
func TestALookOnlyTurnThatMovesToCommitsMadeElsewhereIsNotWarned(t *testing.T) {
	cases := map[string]struct {
		turn func(t *testing.T, r *safetyNetRepo, dir string)
		want string // after lookOnlyWarningOf; %s is the job's branch; "" for none
	}{
		"pulls a merge made on GitHub during the turn": {turn: func(t *testing.T, r *safetyNetRepo, dir string) {
			colleagueCommitsNow(t, r, "main")
			r.git(dir, "pull", "-q", "--ff-only", "origin", "main")
		}},
		"checks out the default branch fetched after a merge during the turn": {turn: func(t *testing.T, r *safetyNetRepo, dir string) {
			colleagueCommitsNow(t, r, "main")
			r.git(dir, "fetch", "-q", "origin")
			r.git(dir, "checkout", "-q", "--detach", "origin/main")
		}},
		"checks out a PR pushed to during the turn": {turn: func(t *testing.T, r *safetyNetRepo, dir string) {
			commit := colleagueCommitsNow(t, r, "feature")
			r.git(r.remote, "update-ref", "refs/pull/5/head", commit)
			r.git(dir, "fetch", "-q", "origin", "refs/pull/5/head:pr-5")
			r.git(dir, "checkout", "-q", "pr-5")
		}},
		"pulls, then makes a commit": {turn: func(t *testing.T, r *safetyNetRepo, dir string) {
			colleagueCommitsNow(t, r, "main")
			r.git(dir, "pull", "-q", "--ff-only", "origin", "main")
			commitIn(t, r.git, "look.txt")(dir)
		}, want: "made a commit on branch %s."},
	}
	for _, setup := range safetyNetSetups {
		for name, c := range cases {
			t.Run(setup.name+", "+name, func(t *testing.T) {
				got, branch := lookOnlyTurnWarnings(t, setup.maxConcurrency, func(r *safetyNetRepo, dir string) { c.turn(t, r, dir) })
				var want []string
				if c.want != "" {
					want = []string{lookOnlyWarningOf + strings.ReplaceAll(c.want, "%s", branch)}
				}
				if !slices.Equal(got, want) {
					t.Errorf("warnings %q, want %q", got, want)
				}
			})
		}
	}
}

// Each way git makes a commit in the folder is told: an amend, a cherry-pick, a merge and a rebase.
func TestEachWayOfMakingACommitInALookOnlyTurnIsTold(t *testing.T) {
	cases := map[string]func(t *testing.T, r *safetyNetRepo, dir string){
		"amends a commit": func(t *testing.T, r *safetyNetRepo, dir string) {
			commitIn(t, r.git, "look.txt")(dir)
			r.git(dir, "commit", "-q", "--amend", "-m", "amended")
		},
		"cherry-picks a commit": func(t *testing.T, r *safetyNetRepo, dir string) {
			colleagueCommitsNow(t, r, "feature")
			r.git(dir, "fetch", "-q", "origin")
			r.git(dir, "cherry-pick", "origin/feature")
		},
		"merges a branch": func(t *testing.T, r *safetyNetRepo, dir string) {
			colleagueCommitsNow(t, r, "feature")
			r.git(dir, "fetch", "-q", "origin")
			r.git(dir, "merge", "-q", "--no-ff", "-m", "merge feature", "origin/feature")
		},
		"rebases its commit onto a newer default branch": func(t *testing.T, r *safetyNetRepo, dir string) {
			commitIn(t, r.git, "look.txt")(dir)
			colleagueCommitsNow(t, r, "main")
			r.git(dir, "fetch", "-q", "origin")
			r.git(dir, "rebase", "-q", "origin/main")
		},
	}
	for _, setup := range safetyNetSetups {
		for name, turn := range cases {
			t.Run(setup.name+", "+name, func(t *testing.T) {
				got, branch := lookOnlyTurnWarnings(t, setup.maxConcurrency, func(r *safetyNetRepo, dir string) { turn(t, r, dir) })
				if want := lookOnlyWarningOf + "made a commit on branch " + branch + "."; len(got) != 1 || got[0] != want {
					t.Errorf("warnings %q, want %q", got, want)
				}
			})
		}
	}
}

// Another job's push of a branch at the commit this folder stands on is not the look-only job's.
func TestAnotherJobsPushOfTheCommitTheFolderStandsOnIsNotTheLookOnlyJobs(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			agent.turns = []func(string){func(string) {}, func(dir string) {
				r.git(r.repo, "push", "-q", "origin", r.git(dir, "rev-parse", "HEAD")+":refs/heads/nairid/other-job-20261203-120000")
			}}
			r.start("j1", "cmsg_1", models.AgentModeAsk)
			lookupsBefore := prLookupsOf(r)

			notices := r.reply("j1", "cmsg_2")

			if got := lookOnlyWarnings(notices); len(got) != 0 {
				t.Errorf("warnings %q, want none", got)
			}
			if got := prLookupsOf(r) - lookupsBefore; got != 0 {
				t.Errorf("%d PR lookups, want none", got)
			}
		})
	}
}

// The note of a turn is used once: a save with no new turn, as when an idle job is stopped, does not
// warn again.
func TestTheLookOnlyWarningIsGivenOncePerTurn(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			agent.turns = []func(string){func(string) {}, commitIn(t, r.git, "look.txt")}
			r.start("j1", "cmsg_1", models.AgentModeAsk)
			if got := lookOnlyWarnings(r.reply("j1", "cmsg_2")); len(got) != 1 {
				t.Fatalf("warnings after the turn %q, want one", got)
			}

			r.handler.saveUnfinishedWork(*r.job("j1"))

			if got := lookOnlyWarnings(r.noticesOf("cmsg_2")); len(got) != 1 {
				t.Errorf("warnings %q, want only the turn's one", got)
			}
		})
	}
}
