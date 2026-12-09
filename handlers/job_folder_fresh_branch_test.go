//go:build !windows

package handlers

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nairid/clients"
	"nairid/internal/testsupport"
	"nairid/models"
)

// answerPRsByState gives the fixture a gh that answers the open-PR lookup in a folder named like web from
// prs-web.json, as before, and the lookup of all PRs of a branch from all-web.json, or with no PR.
func (f *jobFolderFixture) answerPRsByState(t *testing.T) {
	t.Helper()
	script := "#!/bin/sh\nrepo=$(basename \"$(pwd)\")\necho \"$repo $*\" >> '" + filepath.Join(f.ghDir, "calls") + "'\n" +
		"case \"$*\" in\n" +
		"*--state=all*) cat '" + f.ghDir + "'/all-\"$repo\".json 2>/dev/null || echo '[]' ;;\n" +
		"\"pr list\"*) cat '" + f.ghDir + "'/prs-\"$repo\".json 2>/dev/null || echo '[]' ;;\n" +
		"*) exit 1 ;;\nesac\n"
	testsupport.WriteScript(t, filepath.Join(f.ghDir, "gh"), script)
}

func (f *jobFolderFixture) allPRs(t *testing.T, repo, answer string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.ghDir, "all-"+repo+".json"), []byte(answer), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *jobFolderFixture) ghCallsWith(repo, text string) int {
	count := 0
	for _, call := range f.ghCalls() {
		if strings.HasPrefix(call, repo+" ") && strings.Contains(call, text) {
			count++
		}
	}
	return count
}

func openPullRequest41() string {
	return fmt.Sprintf(`[{"number":41,"url":"https://github.com/acme/web/pull/41","createdAt":%q,"isCrossRepository":false}]`,
		time.Now().Add(time.Minute).UTC().Format(time.RFC3339))
}

func pullRequest41(state, head string) string {
	return fmt.Sprintf(`[{"number":41,"state":%q,"createdAt":%q,"headRefOid":%q,"isCrossRepository":false}]`,
		state, time.Now().UTC().Format(time.RFC3339), head)
}

// squashMergeOnGitHub merges branch of the remote into its main as one new commit, as "Squash and merge" does,
// and gives main's new commit.
func (f *jobFolderFixture) squashMergeOnGitHub(t *testing.T, remote, branch string) string {
	t.Helper()
	side := t.TempDir()
	f.git(side, "clone", "-q", remote, ".")
	f.git(side, "fetch", "-q", "origin", branch)
	f.git(side, "merge", "-q", "--squash", "FETCH_HEAD")
	f.git(side, "commit", "-q", "-m", "Fix (#41)")
	f.git(side, "push", "-q", "origin", "main")
	return f.git(side, "rev-parse", "HEAD")
}

// mergeCommitOnGitHub merges branch of the remote into its main with a merge commit and gives main's new commit.
func (f *jobFolderFixture) mergeCommitOnGitHub(t *testing.T, remote, branch string) string {
	t.Helper()
	side := t.TempDir()
	f.git(side, "clone", "-q", remote, ".")
	f.git(side, "fetch", "-q", "origin", branch)
	f.git(side, "merge", "-q", "--no-ff", "-m", "Merge pull request #41", "FETCH_HEAD")
	f.git(side, "push", "-q", "origin", "main")
	return f.git(side, "rev-parse", "HEAD")
}

// inTurn is where the repo folders of a job folder job were while a turn ran.
type inTurn struct{ apiBranch, webBranch, webHead string }

func (f *jobFolderFixture) recordAndWrite(t *testing.T, during *inTurn, file string) func(string) {
	return func(folder string) {
		web := filepath.Join(folder, "acme", "web")
		during.apiBranch = f.git(filepath.Join(folder, "acme", "api"), "branch", "--show-current")
		during.webBranch = f.git(web, "branch", "--show-current")
		during.webHead = f.git(web, "rev-parse", "HEAD")
		if file != "" {
			if err := os.WriteFile(filepath.Join(web, file), []byte(file+"\n"), 0o644); err != nil {
				t.Error(err)
			}
		}
	}
}

// A follow-up after the job's PR in one repo was merged or closed runs with that repo on a fresh branch from its
// newest default branch, as in a job with one repo, and the agent is told so with the repo named. The new work
// goes to the fresh branch: the merged commits are not pushed again. The other repo stays as it is.
func TestAFollowUpAfterAMergedPRInAJobFolderRunsOnAFreshBranchOfThatRepo(t *testing.T) {
	for _, tc := range []struct {
		why      string
		onGitHub func(f *jobFolderFixture, t *testing.T, remote, branch string) string
		state    string
		deleted  bool
	}{
		{"squash-merged, its branch deleted and pruned", func(f *jobFolderFixture, t *testing.T, remote, branch string) string {
			main := f.squashMergeOnGitHub(t, remote, branch)
			f.git(remote, "branch", "-q", "-D", branch)
			f.git(f.web, "fetch", "-q", "--prune", "origin")
			return main
		}, "MERGED", true},
		{"merged with a merge commit, its branch kept", func(f *jobFolderFixture, t *testing.T, remote, branch string) string {
			return f.mergeCommitOnGitHub(t, remote, branch)
		}, "MERGED", false},
		{"closed", func(f *jobFolderFixture, t *testing.T, remote, branch string) string {
			return remoteBranch(remote, "main")
		}, "CLOSED", false},
	} {
		t.Run(tc.why, func(t *testing.T) {
			f := newJobFolderFixture(t)
			f.answerPRsByState(t)
			f.openPRs(t, "web", openPullRequest41())
			f.agent.writeTo = "acme/web"
			f.start(t, "j1", "cmsg_1")
			f.agent.writeTo = ""
			old := *f.job(t, "j1")
			oldBranch := old.Repos[1].BranchName
			oldTip := f.git(f.web, "rev-parse", "refs/heads/"+oldBranch)
			webRemote := f.remoteOf(t, f.web)
			newestMain := tc.onGitHub(f, t, webRemote, oldBranch)
			remoteTipBefore := remoteBranch(webRemote, oldBranch)
			f.openPRs(t, "web", `[]`)
			f.allPRs(t, "web", pullRequest41(tc.state, oldTip))
			var during inTurn
			f.agent.duringRun = f.recordAndWrite(t, &during, "more.txt")
			toldBefore, _ := f.sent(t)

			f.reply(t, "j1", "cmsg_2")

			job := f.job(t, "j1")
			newBranch := job.Repos[1].BranchName
			if during.webBranch == oldBranch || during.webBranch != newBranch || !clients.IsJobBranchName(newBranch) {
				t.Errorf("acme/web was on %q during the turn and is stored on %q, want a fresh job branch, not %q",
					during.webBranch, newBranch, oldBranch)
			}
			if during.webHead != newestMain {
				t.Errorf("the fresh branch is at %.7s, want the newest default branch %.7s", during.webHead, newestMain)
			}
			if during.apiBranch != old.Repos[0].BranchName || job.Repos[0].BranchName != old.Repos[0].BranchName {
				t.Errorf("acme/api was on %q and is stored on %q, want it left on %q", during.apiBranch, job.Repos[0].BranchName, old.Repos[0].BranchName)
			}
			note := fmt.Sprintf("PR #41 was %s. You are on a fresh branch in acme/web. The old branch was %s.", strings.ToLower(tc.state), oldBranch)
			if prompt := f.agent.prompts[len(f.agent.prompts)-1]; !strings.Contains(prompt, note) {
				t.Errorf("the turn was not told %q:\n%s", note, prompt)
			}
			if got := f.git(f.web, "rev-parse", "refs/heads/"+oldBranch); got != oldTip {
				t.Errorf("the old branch moved from %.7s to %.7s", oldTip, got)
			}
			if !gitSucceeds(webRemote, "cat-file", "-e", "refs/heads/"+newBranch+":more.txt") {
				t.Error("the turn's work is not on the fresh branch on GitHub")
			}
			if got := remoteBranch(webRemote, oldBranch); got != remoteTipBefore {
				t.Errorf("the old branch on GitHub is at %q, want it left at %q", got, remoteTipBefore)
			}
			if tc.deleted && remoteBranch(webRemote, oldBranch) != "" {
				t.Error("the merged branch was pushed again")
			}
			texts, _ := f.sent(t)
			want := []string{"Work saved on branch " + newBranch + " in acme/web. No PR is open."}
			if got := texts[len(toldBefore):]; strings.Join(got, "|") != strings.Join(want, "|") {
				t.Errorf("the thread got %q, want %q", got, want)
			}
			if lookups := f.ghCallsWith("web", "--state=all"); lookups != 1 {
				t.Errorf("GitHub was asked %d times for the PRs of acme/web's branch, want once", lookups)
			}
			if lookups := f.ghCallsWith("api", "--state=all"); lookups != 0 {
				t.Errorf("GitHub was asked %d times about acme/api, which the job never pushed", lookups)
			}
		})
	}
}

// An open PR, or no PR, keeps the repo on its branch, and the agent is told of no fresh branch.
func TestAFollowUpInAJobFolderStaysOnItsBranchWhileThePRIsOpenOrThereIsNone(t *testing.T) {
	for why, answer := range map[string]string{
		"open":                    pullRequest41("OPEN", ""),
		"no PR":                   `[]`,
		"a merged PR from a fork": `[{"number":9,"state":"MERGED","isCrossRepository":true}]`,
	} {
		t.Run(why, func(t *testing.T) {
			f := newJobFolderFixture(t)
			f.answerPRsByState(t)
			f.agent.writeTo = "acme/web"
			f.start(t, "j1", "cmsg_1")
			f.agent.writeTo = ""
			oldBranch := f.job(t, "j1").Repos[1].BranchName
			f.allPRs(t, "web", answer)
			var during inTurn
			f.agent.duringRun = f.recordAndWrite(t, &during, "")

			f.reply(t, "j1", "cmsg_2")

			if during.webBranch != oldBranch || f.job(t, "j1").Repos[1].BranchName != oldBranch {
				t.Errorf("acme/web was on %q, want its branch %q", during.webBranch, oldBranch)
			}
			if prompt := f.agent.prompts[len(f.agent.prompts)-1]; strings.Contains(prompt, "fresh branch") {
				t.Errorf("the agent was told of a fresh branch:\n%s", prompt)
			}
		})
	}
}

// Work that is not on GitHub keeps the repo on its branch also after its PR was merged: a commit the save could
// not push, or a file it could not commit. The turn runs there with that work, and nothing of it is lost.
func TestWorkNotOnGitHubKeepsARepoOfAJobFolderOnItsBranchAfterItsPRWasMerged(t *testing.T) {
	for _, tc := range []struct {
		why    string
		refuse func(f *jobFolderFixture, t *testing.T, webRemote string)
		leave  func(f *jobFolderFixture, t *testing.T, web string)
		check  func(f *jobFolderFixture, t *testing.T, web, head string) string
	}{
		{"a commit the save could not push",
			func(f *jobFolderFixture, t *testing.T, webRemote string) {
				testsupport.WriteScript(t, filepath.Join(webRemote, "hooks", "pre-receive"),
					"#!/bin/sh\nwhile read old new ref; do case $ref in refs/heads/nairid/*) exit 1 ;; esac; done\n")
			},
			func(f *jobFolderFixture, t *testing.T, web string) {
				writeIn(t, "c2.txt")(web)
				f.git(web, "add", "c2.txt")
				f.git(web, "commit", "-q", "-m", "c2")
			},
			func(f *jobFolderFixture, t *testing.T, web, head string) string {
				if !gitSucceeds(web, "cat-file", "-e", head+":c2.txt") {
					return "the commit that is not on GitHub is not in the folder"
				}
				return ""
			}},
		{"a file the save could not commit",
			func(f *jobFolderFixture, t *testing.T, _ string) {
				testsupport.WriteScript(t, filepath.Join(f.web, ".git", "hooks", "pre-commit"), "#!/bin/sh\nexit 1\n")
			},
			func(f *jobFolderFixture, t *testing.T, web string) { writeIn(t, "u.txt")(web) },
			func(f *jobFolderFixture, t *testing.T, web, _ string) string {
				if content, err := os.ReadFile(filepath.Join(web, "u.txt")); err != nil || string(content) == "" {
					return "the file that is not committed is gone"
				}
				return ""
			}},
	} {
		t.Run(tc.why, func(t *testing.T) {
			f := newJobFolderFixture(t)
			f.answerPRsByState(t)
			f.openPRs(t, "web", openPullRequest41())
			f.agent.writeTo = "acme/web"
			f.start(t, "j1", "cmsg_1")
			f.agent.writeTo = ""
			oldBranch := f.job(t, "j1").Repos[1].BranchName
			prHead := f.git(f.web, "rev-parse", "refs/heads/"+oldBranch)
			webRemote := f.remoteOf(t, f.web)
			tc.refuse(f, t, webRemote)
			f.agent.duringRun = func(folder string) { tc.leave(f, t, filepath.Join(folder, "acme", "web")) }
			f.reply(t, "j1", "cmsg_2")
			f.squashMergeOnGitHub(t, webRemote, oldBranch)
			f.git(webRemote, "branch", "-q", "-D", oldBranch)
			f.openPRs(t, "web", `[]`)
			f.allPRs(t, "web", pullRequest41("MERGED", prHead))
			logs := testsupport.CaptureLog(t)
			var during inTurn
			f.agent.duringRun = f.recordAndWrite(t, &during, "")

			f.reply(t, "j1", "cmsg_3")

			if during.webBranch != oldBranch || f.job(t, "j1").Repos[1].BranchName != oldBranch {
				t.Errorf("acme/web was on %q, want its branch %q", during.webBranch, oldBranch)
			}
			if why := tc.check(f, t, filepath.Join(f.folderOf("j1"), "acme", "web"), during.webHead); why != "" {
				t.Error(why)
			}
			if prompt := f.agent.prompts[len(f.agent.prompts)-1]; strings.Contains(prompt, "fresh branch") {
				t.Errorf("the agent was told of a fresh branch:\n%s", prompt)
			}
			if !strings.Contains(logs.String(), "Job j1 stays on branch "+oldBranch+" in acme/web") {
				t.Errorf("the log does not say the repo stays:\n%s", logs.String())
			}
		})
	}
}

// All lookups before a turn take at most the time limit of the one lookup of a job with one repo: a GitHub that
// hangs holds the turn no longer with three repos than with one, and every repo stays on its branch.
func TestTheLookupsBeforeATurnInAJobFolderShareOneTimeLimit(t *testing.T) {
	limit := clients.PullRequestLookupTimeout
	clients.PullRequestLookupTimeout = 2 * time.Second
	t.Cleanup(func() { clients.PullRequestLookupTimeout = limit })
	f := newJobFolderFixtureOf(t, "acme/api", "acme/web", "acme/docs")
	f.answerPRsByState(t)
	f.agent.duringRun = func(folder string) {
		for _, repo := range f.names {
			writeIn(t, "fix.txt")(filepath.Join(folder, repo))
		}
	}
	f.start(t, "j1", "cmsg_1")
	old := *f.job(t, "j1")
	testsupport.WriteScript(t, filepath.Join(f.ghDir, "gh"), "#!/bin/sh\necho \"$(basename \"$(pwd)\") $*\" >> '"+
		filepath.Join(f.ghDir, "calls")+"'\ncase \"$*\" in *--state=all*) sleep 20 ;; esac\necho '[]'\n")
	var branches []string
	f.agent.duringRun = func(folder string) {
		for _, repo := range f.names {
			branches = append(branches, f.git(filepath.Join(folder, repo), "branch", "--show-current"))
		}
	}
	started := time.Now()

	f.reply(t, "j1", "cmsg_2")

	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("the follow-up took %s, want the lookups before it stopped after %s in all", took, clients.PullRequestLookupTimeout)
	}
	for i, repo := range old.Repos {
		if i >= len(branches) || branches[i] != repo.BranchName {
			t.Errorf("the turn ran on %q, want every repo on its branch %q", branches, repo.BranchName)
			break
		}
	}
	lookups := 0
	for _, call := range f.ghCalls() {
		if strings.Contains(call, "--state=all") {
			lookups++
		}
	}
	if lookups != 1 {
		t.Errorf("GitHub was asked %d times before the turn, want once before the limit:\n%s", lookups, strings.Join(f.ghCalls(), "\n"))
	}
}

// A look-only job asks GitHub nothing before its turn and stays on its branch, as in a job with one repo.
func TestALookOnlyJobFolderJobAsksGitHubNothingBeforeItsTurn(t *testing.T) {
	f := newJobFolderFixture(t)
	f.answerPRsByState(t)
	f.agent.duringRun = func(folder string) {
		web := filepath.Join(folder, "acme", "web")
		writeIn(t, "look.txt")(web)
		f.git(web, "add", "look.txt")
		f.git(web, "commit", "-q", "-m", "look")
		f.git(web, "push", "-q", "-u", "origin", "HEAD")
	}
	start := startOf("j1", "cmsg_1")
	payload := start.Payload.(models.StartConversationPayload)
	payload.Mode = models.AgentModeAsk
	start.Payload = payload
	if err := f.handler.handleStartConversation(t.Context(), start); err != nil {
		t.Fatal(err)
	}
	oldBranch := f.job(t, "j1").Repos[1].BranchName
	f.allPRs(t, "web", pullRequest41("MERGED", ""))
	var during inTurn
	f.agent.duringRun = f.recordAndWrite(t, &during, "")

	f.reply(t, "j1", "cmsg_2")

	if during.webBranch != oldBranch {
		t.Errorf("acme/web was on %q, want its branch %q", during.webBranch, oldBranch)
	}
	if lookups := f.ghCallsWith("web", "--state=all"); lookups != 0 {
		t.Errorf("GitHub was asked %d times, want never", lookups)
	}
}
