package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nairid/internal/testsupport"
	"nairid/models"
)

// The home repo of the GitLab tests, read at start from its SSH address, and the web page of its project.
const (
	gitLabHomeAddress = "git@gitlab.com:group/sub/project.git"
	gitLabProjectPage = "https://gitlab.com/group/sub/project"
	gitLabAPIProject  = "projects/group%2Fsub%2Fproject/merge_requests?"
)

// What glab can be at start.
const (
	glabLoggedIn  = "logged in"
	glabLoggedOut = "logged out"
	glabMissing   = "missing"
)

// gitLabRepo is a safetyNetRepo whose home repo is gitlab.com/group/sub/project, with a glab first on PATH. glab
// answers the open merge requests of a branch from open-mrs.json and all of them from mrs.json, and writes down
// each run as the folder it ran in, a colon and its arguments, leaving out every argument of the form NAME=value.
type gitLabRepo struct {
	*safetyNetRepo
	glabDir string
}

// onGitLab makes r's home repo the GitLab one, of an agent with key, and runs the start check of glab.
func onGitLab(t *testing.T, r *safetyNetRepo, glab, key string) *gitLabRepo {
	t.Helper()
	g := &gitLabRepo{safetyNetRepo: r, glabDir: t.TempDir()}
	in := func(name string) string { return filepath.Join(g.glabDir, name) }
	script := "#!/bin/sh\nrecorded=''\nfor arg in \"$@\"; do\n" +
		"  case \"$arg\" in *=*) case \"${arg%%=*}\" in ''|*[!A-Za-z0-9_]*) ;; *) continue ;; esac ;; esac\n" +
		"  recorded=\"$recorded $arg\"\ndone\n" +
		"printf '%s:%s\\n' \"$(pwd)\" \"${recorded# }\" >> '" + in("calls") + "'\n" +
		"if [ -f '" + in("missing") + "' ]; then exit 127; fi\n" +
		"case \"$1\" in\n" +
		"auth) if [ -f '" + in("logged-out") + "' ]; then echo 'gitlab.com: not logged in' >&2; exit 1; fi ;;\n" +
		"api) case \"$*\" in *state=opened*) cat '" + in("open-mrs.json") + "' ;; *) cat '" + in("mrs.json") + "' ;; esac ;;\n" +
		"esac\n"
	testsupport.WriteScript(t, in("glab"), script)
	t.Setenv("PATH", g.glabDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	switch glab {
	case glabLoggedOut:
		mark(t, in("logged-out"))
	case glabMissing:
		mark(t, in("missing"))
	}
	g.openMergeRequests()
	g.mergeRequests()
	withAgentKey(t, r.handler, key)
	r.handler.gitUseCase.SetHomeRepo(homeRepoAt(t, gitLabHomeAddress))
	r.handler.gitUseCase.SetHosted(!r.handler.agentsApiClient.IsSelfHosted())
	r.handler.gitUseCase.CheckGitLabCLI()
	return g
}

// gitLabMergeRequest is a merge request as GitLab's API gives it.
type gitLabMergeRequest struct {
	IID             int       `json:"iid"`
	WebURL          string    `json:"web_url"`
	CreatedAt       time.Time `json:"created_at"`
	State           string    `json:"state"`
	SourceProjectID int       `json:"source_project_id"`
	TargetProjectID int       `json:"target_project_id"`
}

func mergeRequestPage(iid string) string { return gitLabProjectPage + "/-/merge_requests/" + iid }

// mergeRequestNow is merge request !12 of the project, opened now and in state.
func mergeRequestNow(state string) gitLabMergeRequest {
	return gitLabMergeRequest{IID: 12, WebURL: mergeRequestPage("12"), CreatedAt: time.Now().UTC(), State: state, SourceProjectID: 7, TargetProjectID: 7}
}

func (g *gitLabRepo) answer(file string, mergeRequests []gitLabMergeRequest) {
	g.t.Helper()
	data, err := json.Marshal(append([]gitLabMergeRequest{}, mergeRequests...))
	if err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.glabDir, file), data, 0o600); err != nil {
		g.t.Fatal(err)
	}
}

func (g *gitLabRepo) openMergeRequests(mergeRequests ...gitLabMergeRequest) {
	g.answer("open-mrs.json", mergeRequests)
}

func (g *gitLabRepo) mergeRequests(mergeRequests ...gitLabMergeRequest) {
	g.answer("mrs.json", mergeRequests)
}

func (g *gitLabRepo) glabCalls() []string {
	data, _ := os.ReadFile(filepath.Join(g.glabDir, "calls"))
	return strings.FieldsFunc(string(data), func(r rune) bool { return r == '\n' })
}

// lookups are the API paths glab was asked. Each must be asked of the host gitlab.com, from the root folder, and
// be one of the merge requests of the project: no other path may be asked.
func (g *gitLabRepo) lookups() []string {
	g.t.Helper()
	var paths []string
	for _, call := range g.glabCalls() {
		folder, args, _ := strings.Cut(call, ":")
		if !strings.HasPrefix(args, "api ") {
			continue
		}
		path, found := strings.CutPrefix(args, "api --hostname gitlab.com ")
		if !found || !strings.HasPrefix(path, gitLabAPIProject) || strings.Contains(path, " ") || folder != "/" {
			g.t.Errorf("glab was asked %q from %q, want only the merge requests of the project, from /", args, folder)
		}
		paths = append(paths, path)
	}
	return paths
}

func lookupOf(branch, state string) string {
	return gitLabAPIProject + "source_branch=" + url.QueryEscape(branch) + "&state=" + state + "&per_page=100"
}

func TestAfterATurnOnGitLabGlabIsAskedForTheOpenMergeRequestOfTheProject(t *testing.T) {
	for _, key := range []string{"nairid_test", "sys_test"} {
		for _, setup := range safetyNetSetups {
			t.Run(key+", "+setup.name, func(t *testing.T) {
				agent := &turnScriptAgent{}
				g := onGitLab(t, newSafetyNetRepo(t, setup.maxConcurrency, agent), glabLoggedIn, key)
				agent.turns = []func(string){
					func(dir string) {
						commitIn(t, g.git, "fix.txt")(dir)
						g.git(dir, "push", "-q", "-u", "origin", "HEAD")
						g.openMergeRequests(mergeRequestNow("opened"))
					},
					writeIn(t, "more.txt"),
				}

				first := g.start("j1", "cmsg_1", models.AgentModeExecute)
				branch := g.job("j1").BranchName
				second := g.reply("j1", "cmsg_2")

				link := "(" + mergeRequestPage("12") + ")"
				if len(first) != 1 || !strings.HasPrefix(first[0], "Agent opened a [") || !strings.HasSuffix(first[0], link) {
					t.Errorf("first turn: %q, want one message that the agent opened %s", first, link)
				}
				if len(second) != 1 || !strings.HasPrefix(second[0], "New commit added: [") || !strings.HasSuffix(second[0], link) {
					t.Errorf("second turn: %q, want one New commit added line in %s", second, link)
				}
				want := []string{lookupOf(branch, "opened"), lookupOf(branch, "all"), lookupOf(branch, "opened")}
				if got := g.lookups(); strings.Join(got, "|") != strings.Join(want, "|") {
					t.Errorf("GitLab was asked\n%q\nwant\n%q", got, want)
				}
				if calls := g.ghCalls(); calls != "" {
					t.Errorf("gh was asked: %q", calls)
				}
				if calls := strings.Join(g.glabCalls(), " "); strings.Contains(calls, "auth") != (key == "nairid_test") {
					t.Errorf("glab's login was asked on agent key %s: %q", key, calls)
				}
			})
		}
	}
}

// Without glab GitLab is not asked and nothing is claimed: no link, no "is open", no warning at a turn, and a job
// whose merge request was merged stays on its branch.
func TestWithoutGlabGitLabIsNotAskedAndNothingIsClaimed(t *testing.T) {
	for _, c := range []struct{ key, glab string }{
		{"nairid_test", glabMissing},
		{"nairid_test", glabLoggedOut},
		{"sys_test", glabMissing},
	} {
		t.Run(c.key+", glab "+c.glab, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, "2", agent)
			g := onGitLab(t, r, c.glab, c.key)
			agent.turns = []func(string){writeIn(t, "fix.txt"), commitAndPush(t, r, "more.txt"), writeIn(t, "last.txt")}
			logs := testsupport.CaptureLog(t)

			first := g.start("j1", "cmsg_1", models.AgentModeExecute)
			old := g.job("j1").BranchName
			g.openMergeRequests(mergeRequestNow("opened"))
			g.mergeRequests(mergeRequestNow("merged"))
			later := append(g.reply("j1", "cmsg_2"), g.reply("j1", "cmsg_3")...)

			if want := "Work saved on branch " + old + "."; len(first) != 1 || first[0] != want {
				t.Errorf("first turn: %q, want only %q", first, want)
			}
			if want := "Work saved on branch " + old + "."; len(later) != 1 || later[0] != want {
				t.Errorf("later turns: %q, want only %q", later, want)
			}
			if got := g.lookups(); len(got) != 0 {
				t.Errorf("GitLab was asked %q", got)
			}
			if branch := g.job("j1").BranchName; branch != old {
				t.Errorf("the job moved from %s to %s", old, branch)
			}
			if strings.Contains(logs.String(), "look up") || strings.Contains(logs.String(), "glab cannot be used") {
				t.Errorf("a turn warned about the lookup:\n%s", logs.String())
			}
		})
	}
}

func TestAMergedOrClosedMergeRequestGivesTheNextTurnAFreshBranch(t *testing.T) {
	for _, state := range []string{"merged", "closed"} {
		t.Run(state, func(t *testing.T) {
			r := newFreshBranchRepo(t, "2")
			g := onGitLab(t, r.safetyNetRepo, glabLoggedIn, "nairid_test")
			var during where
			r.agent.turns = []func(string){writeIn(t, "fix.txt"), during.record(r)}
			g.openMergeRequests(mergeRequestNow("opened"))
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			old := r.job("j1").BranchName
			mergedInto := ""
			if state == "merged" {
				mergedInto = old
			}
			newestMain := r.advanceMain(mergedInto)
			g.openMergeRequests()
			g.mergeRequests(mergeRequestNow(state))

			r.reply("j1", "cmsg_2")

			job := r.job("j1")
			if during.branch == old || during.branch != job.BranchName || during.head != newestMain {
				t.Errorf("the turn ran on %q at %s, the job is on %q; want a fresh branch at %s, not %q",
					during.branch, during.head, job.BranchName, newestMain, old)
			}
			if got := g.lookups(); !strings.Contains(strings.Join(got, "|"), lookupOf(old, "all")) {
				t.Errorf("GitLab was asked %q, want every merge request of %s", got, old)
			}
			if calls := r.ghCalls(); calls != "" {
				t.Errorf("gh was asked: %q", calls)
			}
		})
	}
}

// GitLab locks a merge request while it merges it. The job's closed merge request !11 does not move the job to a
// fresh branch while !12 of the same branch is locked: it is still open.
func TestALockedMergeRequestKeepsTheJobOnItsBranch(t *testing.T) {
	r := newFreshBranchRepo(t, "2")
	g := onGitLab(t, r.safetyNetRepo, glabLoggedIn, "nairid_test")
	var during where
	r.agent.turns = []func(string){writeIn(t, "fix.txt"), during.record(r)}
	g.openMergeRequests(mergeRequestNow("opened"))
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	old := r.job("j1").BranchName
	r.advanceMain("")
	closed := mergeRequestNow("closed")
	closed.IID, closed.WebURL = 11, mergeRequestPage("11")
	g.openMergeRequests()
	g.mergeRequests(mergeRequestNow("locked"), closed)

	r.reply("j1", "cmsg_2")

	if job := r.job("j1"); during.branch != old || job.BranchName != old {
		t.Errorf("the turn ran on %q and the job is on %q; want both on %q", during.branch, job.BranchName, old)
	}
	if got := g.lookups(); !strings.Contains(strings.Join(got, "|"), lookupOf(old, "all")) {
		t.Errorf("GitLab was asked %q, want every merge request of %s", got, old)
	}
}

// The agent pushed its branch itself and opened no merge request: GitLab is asked whether the branch ever had one.
func TestAPushWithoutAMergeRequestIsToldOnlyWhenTheBranchNeverHadOne(t *testing.T) {
	for _, before := range []string{"", "closed"} {
		t.Run("merge request before: "+before, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newRepoThatKnowsItsDefault(t, "2", agent)
			g := onGitLab(t, r, glabLoggedIn, "nairid_test")
			agent.turns = []func(string){commitAndPush(t, r, "fix.txt")}
			if before != "" {
				g.mergeRequests(mergeRequestNow(before))
			}

			notices := g.start("j1", "cmsg_1", models.AgentModeExecute)

			branch := g.job("j1").BranchName
			told := len(notices) == 1 && strings.HasPrefix(notices[0], "Work saved on branch "+branch+". No ")
			if told != (before == "") || len(notices) > 1 {
				t.Errorf("notices %q; want the work-saved line only when the branch never had a merge request", notices)
			}
			if got := g.lookups(); strings.Join(got, "|") != lookupOf(branch, "opened")+"|"+lookupOf(branch, "all") {
				t.Errorf("GitLab was asked %q", got)
			}
		})
	}
}

// A merge request whose link is not the exact page of the project's merge request is not trusted: the thread gets
// no link and no claim.
func TestAMergeRequestLinkOfAnotherProjectIsNeverShown(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	g := onGitLab(t, r, glabLoggedIn, "nairid_test")
	agent.turns = []func(string){
		func(dir string) {
			commitIn(t, g.git, "fix.txt")(dir)
			g.git(dir, "push", "-q", "-u", "origin", "HEAD")
			other := mergeRequestNow("opened")
			other.WebURL = "https://gitlab.com/group/sub/other/-/merge_requests/12"
			g.openMergeRequests(other)
		},
		writeIn(t, "more.txt"),
	}

	first := g.start("j1", "cmsg_1", models.AgentModeExecute)
	second := g.reply("j1", "cmsg_2")

	if len(first) != 0 {
		t.Errorf("first turn: %q, want nothing", first)
	}
	if want := "Work saved on branch " + g.job("j1").BranchName + "."; len(second) != 1 || second[0] != want {
		t.Errorf("second turn: %q, want only %q", second, want)
	}
}

func TestALookOnlyTurnOnGitLabAsksGlabForTheMergeRequest(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	g := onGitLab(t, r, glabLoggedIn, "nairid_test")
	agent.turns = []func(string){func(string) {}, func(dir string) {
		commitIn(t, g.git, "look.txt")(dir)
		g.git(dir, "push", "-q", "-u", "origin", "HEAD")
		g.openMergeRequests(mergeRequestNow("opened"))
	}}
	g.start("j1", "cmsg_1", models.AgentModeAsk)

	notices := g.reply("j1", "cmsg_2")

	branch := g.job("j1").BranchName
	want := lookOnlyWarningOf + "made a commit on branch " + branch + " and pushed it and opened a "
	if got := lookOnlyWarnings(notices); len(got) != 1 || !strings.HasPrefix(got[0], want) {
		t.Errorf("warnings %q, want one that starts %q", got, want)
	}
	if got := g.lookups(); strings.Join(got, "|") != lookupOf(branch, "opened") {
		t.Errorf("GitLab was asked %q", got)
	}
	if calls := g.ghCalls(); calls != "" {
		t.Errorf("gh was asked: %q", calls)
	}
}

// A failed check of a branch the agent pushed warns with the name of the host that was asked. Without glab GitLab
// is not asked, and the start already warned, so the check does not warn.
func TestAFailedCheckOfAPushedBranchWarnsOnTheHostItAsked(t *testing.T) {
	const warning = "Failed to check branch nairid/pushed of job j1 on %s, so its thread is not told the work is there: git ls-remote failed"
	for _, c := range []struct {
		name, glab string // glab "" is a home repo not on GitLab
		want       string // "" is no warning
	}{
		{"not on GitLab", "", fmt.Sprintf(warning, "GitHub")},
		{"on GitLab, glab logged in", glabLoggedIn, fmt.Sprintf(warning, "GitLab")},
		{"on GitLab, glab missing", glabMissing, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRepoThatKnowsItsDefault(t, "1", &turnScriptAgent{})
			if c.glab != "" {
				onGitLab(t, r, c.glab, "nairid_test")
			}
			job := models.JobData{JobID: "j1", BranchName: "nairid/pushed", StartedAt: time.Now()}
			r.git(r.repo, "checkout", "-q", "-b", job.BranchName)
			commitAndPush(t, r, "fix.txt")(r.repo)
			r.git(r.repo, "remote", "set-url", "origin", filepath.Join(r.ghDir, "gone"))
			logs := testsupport.CaptureLog(t)

			r.handler.agentPushedTheJobBranchWithoutAnyPR(context.Background(), job, r.handler.gitUseCase.HomeRepo())

			text := logs.String()
			warned := strings.Count(text, "Failed to check branch")
			if c.want == "" && warned != 0 || c.want != "" && (warned != 1 || !strings.Contains(text, c.want)) {
				t.Errorf("the log is\n%s\nwant %q", text, c.want)
			}
		})
	}
}
