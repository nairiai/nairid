package handlers

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nairid/clients"
	"nairid/models"
	"nairid/services"
)

// promptAgent is a turnScriptAgent that writes down what each follow-up turn was given.
type promptAgent struct {
	*turnScriptAgent
	mu            sync.Mutex
	messages      []string
	systemPrompts []string
}

func (a *promptAgent) ContinueConversationWithProgress(
	ctx context.Context, sessionID, prompt, systemPrompt, workDir, effort string, timeout time.Duration, progress services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	a.mu.Lock()
	a.messages = append(a.messages, prompt)
	a.systemPrompts = append(a.systemPrompts, systemPrompt)
	a.mu.Unlock()
	return a.turnScriptAgent.ContinueConversationWithProgress(ctx, sessionID, prompt, systemPrompt, workDir, effort, timeout, progress)
}

func (a *promptAgent) lastTurn() (message, systemPrompt string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.messages) == 0 {
		return "", ""
	}
	return a.messages[len(a.messages)-1], a.systemPrompts[len(a.systemPrompts)-1]
}

type freshBranchRepo struct {
	*safetyNetRepo
	agent *promptAgent
}

// newFreshBranchRepo is newSafetyNetRepo with a gh that answers the PRs of a branch, all states, from
// the file branch-prs.json, and fails that call while the file gh-fails exists.
func newFreshBranchRepo(t *testing.T, maxConcurrency string) *freshBranchRepo {
	t.Helper()
	script := &turnScriptAgent{}
	r := &freshBranchRepo{safetyNetRepo: newSafetyNetRepo(t, maxConcurrency, script), agent: &promptAgent{turnScriptAgent: script}}
	r.handler.claudeService = r.agent
	in := func(name string) string { return filepath.Join(r.ghDir, name) }
	gh := "#!/bin/sh\necho \"$*\" >> '" + in("calls") + "'\n" +
		"case \"$*\" in\n" +
		"*--state=all*) if [ -f '" + in("gh-fails") + "' ]; then echo 'HTTP 502: Bad Gateway' >&2; exit 1; fi; cat '" + in("branch-prs.json") + "' ;;\n" +
		"\"pr list\"*) cat '" + in("prs.json") + "' ;;\n" +
		"esac\n"
	if err := os.WriteFile(in("gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	r.prsOfBranch(`[]`)
	return r
}

func (r *freshBranchRepo) prsOfBranch(answer string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.ghDir, "branch-prs.json"), []byte(answer), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *freshBranchRepo) ghFails() { mark(r.t, filepath.Join(r.ghDir, "gh-fails")) }

func (r *freshBranchRepo) prLookups() int {
	return strings.Count(r.ghCalls(), "--state=all")
}

// advanceMain puts a new commit on the remote's default branch, merging branch into it when one is
// given, and returns the new commit.
func (r *freshBranchRepo) advanceMain(branch string) string {
	r.t.Helper()
	clone := r.t.TempDir()
	r.git(clone, "clone", "-q", r.remote, ".")
	if branch != "" {
		r.git(clone, "merge", "-q", "--no-ff", "origin/"+branch, "-m", "Merge pull request #41")
	} else {
		commitIn(r.t, r.git, "someone-else.txt")(clone)
	}
	r.git(clone, "push", "-q", "origin", "main")
	return r.git(clone, "rev-parse", "HEAD")
}

func (r *freshBranchRepo) hasLocalBranch(branch string) bool {
	return gitSucceeds(r.repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
}

// where records the branch and commit the agent's folder is on during a turn.
type where struct{ branch, head string }

func (w *where) record(r *freshBranchRepo) func(string) {
	return func(dir string) {
		w.branch = r.git(dir, "branch", "--show-current")
		w.head = r.git(dir, "rev-parse", "HEAD")
	}
}

func pullRequestsOfBranch(number int, state string) string {
	return fmt.Sprintf(`[{"number":%d,"state":%q,"isCrossRepository":false}]`, number, state)
}

func TestAMergedOrClosedPRGivesTheNextTurnAFreshBranch(t *testing.T) {
	for _, setup := range safetyNetSetups {
		for _, state := range []string{"MERGED", "CLOSED"} {
			for _, platform := range platforms {
				t.Run(setup.name+", "+state+", "+platform, func(t *testing.T) {
					runAsNairidOn(t, platform)
					r := newFreshBranchRepo(t, setup.maxConcurrency)
					var during where
					r.agent.turns = []func(string){writeIn(t, "fix.txt"), during.record(r)}
					openPRNow(r.safetyNetRepo, "41")
					r.start("j1", "cmsg_1", models.AgentModeExecute)
					old := *r.job("j1")
					if old.PullRequestID != "41" {
						t.Fatalf("the job's open PR is %q, want 41", old.PullRequestID)
					}
					oldCommit := r.git(r.repo, "rev-parse", "refs/heads/"+old.BranchName)
					mergedInto := ""
					if state == "MERGED" {
						mergedInto = old.BranchName
					}
					newestMain := r.advanceMain(mergedInto)
					r.openPRs(`[]`)
					r.prsOfBranch(pullRequestsOfBranch(41, state))
					lookupsBefore := r.prLookups()

					r.reply("j1", "cmsg_2")

					job := r.job("j1")
					if during.branch == old.BranchName || during.branch != job.BranchName || !clients.IsJobBranchName(during.branch) {
						t.Errorf("the turn ran on %q, the job is on %q; want a fresh job branch, not %q", during.branch, job.BranchName, old.BranchName)
					}
					if during.head != newestMain {
						t.Errorf("the fresh branch is at %s, want the newest default branch %s", during.head, newestMain)
					}
					if job.PullRequestID != "" {
						t.Errorf("the job's open PR is still %q", job.PullRequestID)
					}
					if len(job.PullRequests) != len(old.PullRequests) {
						t.Errorf("the job's PRs %v, want them left as %v", job.PullRequests, old.PullRequests)
					}
					note := fmt.Sprintf("PR #41 was %s. You are on a fresh branch. The old branch was %s.", strings.ToLower(state), old.BranchName)
					message, systemPrompt := r.agent.lastTurn()
					if !strings.Contains(message, note) {
						t.Errorf("the turn's message does not tell the agent %q:\n%s", note, message)
					}
					if strings.Contains(message+systemPrompt, "pull/41") {
						t.Errorf("the turn still names PR 41 as the job's open PR")
					}
					if got := r.prLookups() - lookupsBefore; got != 1 {
						t.Errorf("%d PR lookups at the follow-up, want 1", got)
					}
					if !r.hasLocalBranch(old.BranchName) || r.git(r.repo, "rev-parse", "refs/heads/"+old.BranchName) != oldCommit {
						t.Errorf("the old branch was deleted or moved")
					}
					if err := r.handler.gitUseCase.CleanupStaleBranches(); err != nil {
						t.Fatal(err)
					}
					if r.hasLocalBranch(old.BranchName) {
						t.Errorf("the old branch, all on GitHub, was not deleted by the clean-up")
					}
				})
			}
		}
	}
}

func TestABranchDeletedOnGitHubGivesTheNextTurnAFreshBranch(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			r := newFreshBranchRepo(t, setup.maxConcurrency)
			var during where
			r.agent.turns = []func(string){writeIn(t, "fix.txt"), during.record(r)}
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			old := *r.job("j1")
			r.git(r.remote, "branch", "-q", "-D", old.BranchName)
			r.ghFails()

			notices := r.reply("j1", "cmsg_2")

			job := r.job("j1")
			if during.branch == old.BranchName || during.branch != job.BranchName {
				t.Errorf("the turn ran on %q, the job is on %q; want a fresh branch, not %q", during.branch, job.BranchName, old.BranchName)
			}
			note := "The branch of this job was deleted on GitHub. You are on a fresh branch. The old branch was " + old.BranchName + "."
			if message, _ := r.agent.lastTurn(); !strings.Contains(message, note) {
				t.Errorf("the turn's message does not tell the agent %q:\n%s", note, message)
			}
			if len(notices) != 0 {
				t.Errorf("notices %q, want none", notices)
			}
			if err := r.handler.gitUseCase.CleanupStaleBranches(); err != nil {
				t.Fatal(err)
			}
			if !gitSucceeds(r.repo, "cat-file", "-e", "refs/heads/"+old.BranchName+":fix.txt") {
				t.Errorf("the old branch, whose work GitHub no longer has, is gone")
			}
		})
	}
}

func TestAnOpenPROrNoAnswerKeepsTheJobOnItsBranch(t *testing.T) {
	answers := map[string]func(r *freshBranchRepo){
		"open PR": func(r *freshBranchRepo) { r.prsOfBranch(pullRequestsOfBranch(41, "OPEN")) },
		"open PR after a merged one": func(r *freshBranchRepo) {
			r.prsOfBranch(`[{"number":42,"state":"MERGED"},{"number":41,"state":"OPEN"}]`)
		},
		"no PR":                 func(r *freshBranchRepo) { r.prsOfBranch(`[]`) },
		"merged PR from a fork": func(r *freshBranchRepo) { r.prsOfBranch(`[{"number":9,"state":"MERGED","isCrossRepository":true}]`) },
		"gh fails":              func(r *freshBranchRepo) { r.prsOfBranch(pullRequestsOfBranch(41, "MERGED")); r.ghFails() },
	}
	for _, setup := range safetyNetSetups {
		for name, answer := range answers {
			t.Run(setup.name+", "+name, func(t *testing.T) {
				r := newFreshBranchRepo(t, setup.maxConcurrency)
				var during where
				r.agent.turns = []func(string){writeIn(t, "fix.txt"), during.record(r)}
				r.start("j1", "cmsg_1", models.AgentModeExecute)
				old := *r.job("j1")
				answer(r)

				r.reply("j1", "cmsg_2")

				if during.branch != old.BranchName || r.job("j1").BranchName != old.BranchName {
					t.Errorf("the turn ran on %q, want the job's branch %q", during.branch, old.BranchName)
				}
				if message, systemPrompt := r.agent.lastTurn(); strings.Contains(message+systemPrompt, "fresh branch") {
					t.Errorf("the agent was told of a fresh branch")
				}
				if got := r.prLookups(); got != 1 {
					t.Errorf("%d PR lookups, want 1", got)
				}
			})
		}
	}
}

// A look-only job has no PR of its own: GitHub is not asked, and the job stays on its branch, also
// when that branch was deleted on GitHub.
func TestALookOnlyJobAsksGitHubNothingAndKeepsItsBranch(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			r := newFreshBranchRepo(t, setup.maxConcurrency)
			var second, third where
			pushed := func(dir string) { r.git(dir, "push", "-q", "-u", "origin", "HEAD") }
			r.agent.turns = []func(string){pushed, second.record(r), third.record(r)}
			r.start("j1", "cmsg_1", models.AgentModeAsk)
			branch := r.job("j1").BranchName
			r.prsOfBranch(pullRequestsOfBranch(41, "MERGED"))

			r.reply("j1", "cmsg_2")
			r.git(r.remote, "branch", "-q", "-D", branch)
			r.reply("j1", "cmsg_3")

			if second.branch != branch || third.branch != branch || r.job("j1").BranchName != branch {
				t.Errorf("the turns ran on %q and %q, want the job's branch %q", second.branch, third.branch, branch)
			}
			if got := r.prLookups(); got != 0 {
				t.Errorf("%d PR lookups, want none", got)
			}
		})
	}
}

// Work that is not on GitHub when the PR was merged is still there after the move: files that could
// not be committed come back on the fresh branch, and commits that could not be pushed stay on the
// old branch, which the clean-up keeps.
func TestWorkNotOnGitHubSurvivesTheFreshBranch(t *testing.T) {
	refuseCommits := func(r *freshBranchRepo, refuse bool) {
		hook := filepath.Join(r.repo, ".git", "hooks", "pre-commit")
		if !refuse {
			_ = os.Remove(hook)
			return
		}
		if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name                  string
		uncommitted, unpushed bool
	}{
		{"uncommitted files", true, false},
		{"unpushed commits", false, true},
		{"both", true, true},
	}
	for _, setup := range safetyNetSetups {
		for _, c := range cases {
			t.Run(setup.name+", "+c.name, func(t *testing.T) {
				r := newFreshBranchRepo(t, setup.maxConcurrency)
				var during where
				var fileBack, commitAlong bool
				r.agent.turns = []func(string){
					func(dir string) {
						commitIn(t, r.git, "pr.txt")(dir)
						r.git(dir, "push", "-q", "-u", "origin", "HEAD")
						if c.unpushed {
							commitIn(t, r.git, "c2.txt")(dir)
							r.refuseEveryPush(true)
						}
						if c.uncommitted {
							refuseCommits(r, true)
							writeIn(t, "u.txt")(dir)
						}
					},
					func(dir string) {
						during.record(r)(dir)
						_, err := os.Stat(filepath.Join(dir, "u.txt"))
						fileBack = err == nil
						_, err = os.Stat(filepath.Join(dir, "c2.txt"))
						commitAlong = err == nil
						r.refuseEveryPush(false)
					},
				}
				r.start("j1", "cmsg_1", models.AgentModeExecute)
				old := *r.job("j1")
				refuseCommits(r, false)
				r.prsOfBranch(pullRequestsOfBranch(41, "MERGED"))

				r.reply("j1", "cmsg_2")

				job := r.job("j1")
				if during.branch == old.BranchName || during.branch != job.BranchName {
					t.Fatalf("the turn ran on %q, want a fresh branch", during.branch)
				}
				if commitAlong {
					t.Errorf("an old commit came along to the fresh branch")
				}
				if c.uncommitted && (!fileBack || !r.remoteHas(job.BranchName, "u.txt")) {
					t.Errorf("the uncommitted file: back in the folder %v, on the fresh branch on GitHub %v", fileBack, r.remoteHas(job.BranchName, "u.txt"))
				}
				if c.unpushed {
					if err := r.handler.gitUseCase.CleanupStaleBranches(); err != nil {
						t.Fatal(err)
					}
					if !gitSucceeds(r.repo, "cat-file", "-e", "refs/heads/"+old.BranchName+":c2.txt") {
						t.Errorf("the unpushed commit is not on the old branch")
					}
				}
			})
		}
	}
}
