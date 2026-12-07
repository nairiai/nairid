package handlers

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nairid/models"
)

var folderBreaks = map[string]func(t *testing.T, r *safetyNetRepo){
	"the remote is gone": func(t *testing.T, r *safetyNetRepo) {
		r.git(r.repo, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "no-such-remote"))
	},
	"the default branch is unknown": func(t *testing.T, r *safetyNetRepo) {
		r.git(r.remote, "symbolic-ref", "HEAD", "refs/heads/missing")
	},
	"the folder is locked": func(t *testing.T, r *safetyNetRepo) {
		dir := cmp.Or(r.job("j1").WorktreePath, r.repo)
		lock := filepath.Join(r.git(dir, "rev-parse", "--absolute-git-dir"), "index.lock")
		if err := os.WriteFile(lock, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	},
}

const notResumedText = "The agent restarted and could not resume this conversation. Please send your message again."

// A turn whose thread was told a line about the job's work, and whose folder git then cannot prepare, ends with
// nairid's own words: git's text, with its paths, is in the log only. The text still starts with the words on
// which the backend closes the job. A job too old to recover gets only nairid's lines. A turn that told nothing
// before git failed keeps git's text, as before. With the default branch unknown, whether the save gets through
// depends on the push guard the build has; the thread rule holds either way.
func TestAFolderNotPreparedAfterALineAboutTheWorkIsToldInNairidsWords(t *testing.T) {
	couldNotSave := "Nairi could not save this work to GitHub: the push was refused. It is still in the agent's folder. Mention the agent in this thread and ask it to push the work."
	workSaved := func(branch string) string { return "Work saved on branch " + branch + ". No PR is open." }
	notPrepared := "nairid encountered error: failed to prepare Git environment"
	cases := []struct {
		name, path, brk, maxConcurrency string
		want                            func(branch string) [][]string
	}{
		{"a start run again", "start again", "the remote is gone", "2", func(string) [][]string {
			return [][]string{{couldNotSave, notPrepared}}
		}},
		{"a start run again", "start again", "the default branch is unknown", "2", func(branch string) [][]string {
			return [][]string{{workSaved(branch), notPrepared}, {couldNotSave, notPrepared}}
		}},
		{"a follow-up after a failed save", "follow-up", "the folder is locked", "1", func(branch string) [][]string {
			return [][]string{{workSaved(branch), "nairid encountered error: failed to switch to the job's branch"}}
		}},
		{"too old", "too old", "the remote is gone", "1", func(string) [][]string { return [][]string{{notResumedText}} }},
		{"too old", "too old", "the remote is gone", "2", func(string) [][]string { return [][]string{{notResumedText}} }},
		{"too old", "too old", "the default branch is unknown", "1", func(branch string) [][]string {
			return [][]string{{workSaved(branch), notResumedText}, {notResumedText}}
		}},
		{"too old", "too old", "the default branch is unknown", "2", func(branch string) [][]string {
			return [][]string{{workSaved(branch), notResumedText}, {notResumedText}}
		}},
	}
	for _, c := range cases {
		t.Run(c.name+", "+c.brk+", "+c.maxConcurrency, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, c.maxConcurrency, agent)
			agent.turns = []func(string){commitIn(t, r.git, "t1.txt"), writeIn(t, "t2.txt")}
			if c.path == "follow-up" {
				r.refuseEveryPush(true)
			}
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			r.refuseEveryPush(false)
			branch := r.job("j1").BranchName
			told := len(noticesForJob(r, "j1"))

			switch c.path {
			case "start again":
				leaveCutShortTurn(t, r, true, time.Now())
				if _, err := r.handler.appState.ChangeJob("j1", cutTurnUnfinished); err != nil {
					t.Fatal(err)
				}
				folderBreaks[c.brk](t, r)
				recoverAtStart(t, r)
			case "too old":
				leaveCutShortTurn(t, r, false, time.Now().Add(-25*time.Hour))
				folderBreaks[c.brk](t, r)
				recoverAtStart(t, r)
			case "follow-up":
				folderBreaks[c.brk](t, r)
				r.handler.HandleMessage(followUpTo("j1", "cmsg_2"))
			}

			got, want := noticesForJob(r, "j1")[told:], c.want(branch)
			if !slices.ContainsFunc(want, func(texts []string) bool { return slices.Equal(got, texts) }) {
				t.Errorf("the thread was told\n%q\nwant one of\n%q", got, want)
			}
		})
	}

	t.Run("a follow-up that told nothing first keeps today's error text", func(t *testing.T) {
		agent := &turnScriptAgent{}
		r := newSafetyNetRepo(t, "2", agent)
		agent.turns = []func(string){writeIn(t, "t1.txt")}
		r.start("j1", "cmsg_1", models.AgentModeExecute)
		told := len(noticesForJob(r, "j1"))
		folderBreaks["the remote is gone"](t, r)

		r.handler.HandleMessage(followUpTo("j1", "cmsg_2"))

		got := noticesForJob(r, "j1")[told:]
		prefix := "nairid encountered error: failed to prepare worktree for job: "
		if len(got) != 1 || !strings.HasPrefix(got[0], prefix) || len(got[0]) == len(prefix) {
			t.Errorf("the thread was told %q, want one error that goes on after %q, as today", got, prefix)
		}
	})
}
