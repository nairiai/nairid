package handlers

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nairid/internal/testsupport"
	"nairid/models"
)

const secureModeSentences = "This agent runs in secure mode, so it cannot push or open PRs by itself. How to allow it: https://nairi.ai/docs/help/secure-mode-pull-requests"

func stopFailingLookups(t *testing.T, fails string) {
	t.Helper()
	if err := os.Remove(fails); err != nil {
		t.Fatal(err)
	}
}

// nairid pushed what the agent left, and GitHub did not answer which PR the branch has. The agent may have
// opened one in that turn, so the thread is told only where the work is. The next turn's lookup finds the
// agent's PR and gives its card.
func TestAFailedLookupAfterNairidPushedSaysOnlyWhereTheWorkIs(t *testing.T) {
	const card = "Agent opened a [pull request](https://github.com/acme/api/pull/41)"
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			agent.turns = []func(string){
				func(dir string) {
					commitAndPush(t, r, "fix.txt")(dir)
					openPRNow(r, "41")
					writeIn(t, "left.txt")(dir)
				},
				func(string) {},
			}
			fails := failOpenLookups(t, r)

			first := r.start("j1", "cmsg_1", models.AgentModeExecute)
			branch := r.job("j1").BranchName
			stopFailingLookups(t, fails)
			second := r.reply("j1", "cmsg_2")

			if want := []string{"Work saved on branch " + branch + "."}; !slices.Equal(first, want) {
				t.Errorf("turn 1, the lookup failed: notices %q, want %q", first, want)
			}
			if !r.remoteHas(branch, "left.txt") {
				t.Errorf("the work nairid saved is not on %s on GitHub", branch)
			}
			if want := []string{card}; !slices.Equal(second, want) {
				t.Errorf("turn 2, the lookup works: notices %q, want %q", second, want)
			}
		})
	}
}

// When GitHub answered that the branch has no open PR, the thread is told so, as before.
func TestALookupThatFoundNoPRAfterNairidPushedSaysNoPRIsOpen(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			agent.turns = []func(string){writeIn(t, "left.txt")}

			notices := r.start("j1", "cmsg_1", models.AgentModeExecute)

			if want := []string{"Work saved on branch " + r.job("j1").BranchName + ". No PR is open."}; !slices.Equal(notices, want) {
				t.Errorf("notices %q, want %q", notices, want)
			}
		})
	}
}

// A job that knows its PR keeps today's line when the lookup fails: the commit is named with the PR it knows.
func TestAFailedLookupOfAJobThatKnowsItsPRStillNamesThatPR(t *testing.T) {
	const url = "https://github.com/acme/api/pull/41"
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			agent.turns = []func(string){
				func(dir string) { commitAndPush(t, r, "fix.txt")(dir); openPRNow(r, "41") },
				writeIn(t, "more.txt"),
			}

			r.start("j1", "cmsg_1", models.AgentModeExecute)
			failOpenLookups(t, r)
			second := r.reply("j1", "cmsg_2")

			if len(second) != 1 || !strings.HasPrefix(second[0], "New commit added: [") || !strings.HasSuffix(second[0], " in [#41]("+url+")") {
				t.Errorf("turn 2, the lookup failed: notices %q, want one New commit added line for #41", second)
			}
		})
	}
}

// In secure mode a failed lookup leaves out only "No PR is open.": the secure-mode sentences still come with
// the job's first save, and only then.
func TestInSecureModeAFailedLookupLeavesOutOnlyTheNoPRSentence(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			r.handler.SetSecureMode(true)
			agent.turns = []func(string){writeIn(t, "one.txt"), writeIn(t, "two.txt"), writeIn(t, "three.txt")}
			fails := failOpenLookups(t, r)

			first := r.start("j1", "cmsg_1", models.AgentModeExecute)
			second := r.reply("j1", "cmsg_2")
			stopFailingLookups(t, fails)
			third := r.reply("j1", "cmsg_3")

			branch := r.job("j1").BranchName
			if want := []string{"Work saved on branch " + branch + ". " + secureModeSentences}; !slices.Equal(first, want) {
				t.Errorf("turn 1, the lookup failed: notices %q, want %q", first, want)
			}
			if want := []string{"Work saved on branch " + branch + "."}; !slices.Equal(second, want) {
				t.Errorf("turn 2, the lookup failed: notices %q, want %q", second, want)
			}
			if want := []string{"Work saved on branch " + branch + ". No PR is open."}; !slices.Equal(third, want) {
				t.Errorf("turn 3, the lookup works: notices %q, want %q", third, want)
			}
			if !r.job("j1").SecureModeTold {
				t.Errorf("the job is not stored as told about secure mode")
			}
		})
	}
}

// The short line marks its branch as told, as the long one does: when the agent then pushes more to that
// branch itself and GitHub answers that it has no PR, nothing more is said.
func TestAfterTheShortWorkSavedLineAPushByTheAgentBringsNoSecondLine(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newRepoThatKnowsItsDefault(t, setup.maxConcurrency, agent)
			agent.turns = []func(string){writeIn(t, "left.txt"), commitAndPush(t, r, "fix.txt")}
			fails := failOpenLookups(t, r)

			first := r.start("j1", "cmsg_1", models.AgentModeExecute)
			branch := r.job("j1").BranchName
			told := r.job("j1").WorkSavedTold
			stopFailingLookups(t, fails)
			second := r.reply("j1", "cmsg_2")

			if want := []string{"Work saved on branch " + branch + "."}; !slices.Equal(first, want) {
				t.Errorf("turn 1, the lookup failed: notices %q, want %q", first, want)
			}
			if told != branch {
				t.Errorf("after the short line the job is stored as told about %q, want %q", told, branch)
			}
			if !r.remoteHas(branch, "fix.txt") || len(second) != 0 {
				t.Errorf("turn 2, the agent pushed to %s and the lookup works: notices %q, want none", branch, second)
			}
		})
	}
}

// failLookupsInJobFolderRepo makes gh fail the PR lookup in the repo folder named repo, as web, while the
// other repos are answered as before.
func (f *jobFolderFixture) failLookupsInJobFolderRepo(t *testing.T, repo string) {
	t.Helper()
	script := "#!/bin/sh\nrepo=$(basename \"$(pwd)\")\necho \"$repo $*\" >> '" + filepath.Join(f.ghDir, "calls") + "'\n" +
		"if [ \"$repo\" = '" + repo + "' ]; then echo 'To get started with GitHub CLI, please run:  gh auth login' >&2; exit 4; fi\n" +
		"case \"$1 $2\" in \"pr list\") cat '" + f.ghDir + "'/prs-\"$repo\".json 2>/dev/null || echo '[]' ;; *) exit 1 ;; esac\n"
	testsupport.WriteScript(t, filepath.Join(f.ghDir, "gh"), script)
}

// In a job folder each repo's line follows the same rule: "No PR is open." only where GitHub answered.
// In secure mode the secure-mode sentences stay the message's last line.
func TestAFailedLookupInOneRepoOfAJobFolderSaysOnlyWhereItsWorkIs(t *testing.T) {
	for _, secure := range []bool{false, true} {
		name := "not secure mode"
		if secure {
			name = "secure mode"
		}
		t.Run(name, func(t *testing.T) {
			f := newJobFolderFixture(t)
			f.handler.SetSecureMode(secure)
			told := 0
			f.start(t, "j1", "cmsg_1")
			branch := f.job(t, "j1").BranchName
			f.failLookupsInJobFolderRepo(t, "web")

			f.turnLeaving(t, "j1", "cmsg_2", "acme/api/a.txt", "acme/web/w.txt")

			want := "Work saved on branch " + branch + " in acme/api. No PR is open.\n" +
				"Work saved on branch " + branch + " in acme/web."
			if secure {
				want += "\n" + secureModeSentences
			}
			if got := f.newTexts(t, &told); !slices.Equal(got, []string{want}) {
				t.Errorf("told %q, want %q", got, []string{want})
			}
		})
	}
}
