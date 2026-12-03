package handlers

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	ctx context.Context, sessionID, prompt, systemPrompt, workDir, effort string, timeout time.Duration, outboundDir string, progress services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	a.mu.Lock()
	a.messages = append(a.messages, prompt)
	a.systemPrompts = append(a.systemPrompts, systemPrompt)
	a.mu.Unlock()
	return a.turnScriptAgent.ContinueConversationWithProgress(ctx, sessionID, prompt, systemPrompt, workDir, effort, timeout, outboundDir, progress)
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
// the file branch-prs.json. That call fails while the file gh-fails exists, hangs while gh-hangs
// exists, and is rate limited once when gh-rate-limited exists.
func newFreshBranchRepo(t *testing.T, maxConcurrency string) *freshBranchRepo {
	t.Helper()
	script := &turnScriptAgent{}
	r := &freshBranchRepo{safetyNetRepo: newSafetyNetRepo(t, maxConcurrency, script), agent: &promptAgent{turnScriptAgent: script}}
	r.handler.claudeService = r.agent
	in := func(name string) string { return filepath.Join(r.ghDir, name) }
	gh := "#!/bin/sh\necho \"$*\" >> '" + in("calls") + "'\n" +
		"case \"$*\" in\n" +
		"*--state=all*) if [ -f '" + in("gh-fails") + "' ]; then echo 'HTTP 502: Bad Gateway' >&2; exit 1; fi\n" +
		"  if [ -f '" + in("gh-hangs") + "' ]; then sleep 60; fi\n" +
		"  if [ -f '" + in("gh-rate-limited") + "' ]; then rm '" + in("gh-rate-limited") + "'; echo 'API rate limit exceeded' >&2; exit 1; fi\n" +
		"  cat '" + in("branch-prs.json") + "' ;;\n" +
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

// pullRequestsOfBranch is gh's answer for one PR opened now.
func pullRequestsOfBranch(number int, state string) string {
	return pullRequestOfBranchOpenedAt(number, state, time.Now())
}

func pullRequestOfBranchOpenedAt(number int, state string, openedAt time.Time) string {
	return fmt.Sprintf(`[{"number":%d,"state":%q,"createdAt":%q,"isCrossRepository":false}]`, number, state, openedAt.UTC().Format(time.RFC3339))
}

func (r *freshBranchRepo) refuseCommits(refuse bool) {
	r.t.Helper()
	hook := filepath.Join(r.repo, ".git", "hooks", "pre-commit")
	if !refuse {
		_ = os.Remove(hook)
		return
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		r.t.Fatal(err)
	}
}

func (r *freshBranchRepo) folderOf(jobID string) string {
	return cmp.Or(r.job(jobID).WorktreePath, r.repo)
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

func TestABranchDeletedOnGitHubGivesTheNextTurnAFreshBranchOnceItsWorkIsOnGitHub(t *testing.T) {
	for _, setup := range safetyNetSetups {
		for _, mergedFirst := range []bool{true, false} {
			name := setup.name + ", its work merged into the default branch"
			if !mergedFirst {
				name = setup.name + ", its work nowhere else on GitHub"
			}
			t.Run(name, func(t *testing.T) {
				r := newFreshBranchRepo(t, setup.maxConcurrency)
				var during where
				r.agent.turns = []func(string){writeIn(t, "fix.txt"), during.record(r)}
				r.start("j1", "cmsg_1", models.AgentModeExecute)
				old := *r.job("j1")
				if mergedFirst {
					r.advanceMain(old.BranchName)
				}
				r.git(r.remote, "branch", "-q", "-D", old.BranchName)
				r.ghFails()

				notices := r.reply("j1", "cmsg_2")

				job := r.job("j1")
				note := "The branch of this job was deleted on GitHub. You are on a fresh branch. The old branch was " + old.BranchName + "."
				message, _ := r.agent.lastTurn()
				if !mergedFirst {
					if during.branch != old.BranchName || job.BranchName != old.BranchName || strings.Contains(message, note) {
						t.Errorf("the turn ran on %q, the job is on %q; want the old branch %q, kept", during.branch, job.BranchName, old.BranchName)
					}
					if !gitSucceeds(r.repo, "cat-file", "-e", "refs/heads/"+old.BranchName+":fix.txt") {
						t.Errorf("the old branch lost its work")
					}
					return
				}
				if during.branch == old.BranchName || during.branch != job.BranchName {
					t.Errorf("the turn ran on %q, the job is on %q; want a fresh branch, not %q", during.branch, job.BranchName, old.BranchName)
				}
				if !strings.Contains(message, note) {
					t.Errorf("the turn's message does not tell the agent %q:\n%s", note, message)
				}
				if len(notices) != 0 {
					t.Errorf("notices %q, want none", notices)
				}
			})
		}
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

// Files that could not be committed when the PR was merged come back on the fresh branch and reach
// GitHub there.
func TestUncommittedFilesComeBackOnTheFreshBranch(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			r := newFreshBranchRepo(t, setup.maxConcurrency)
			var during where
			var fileBack bool
			r.agent.turns = []func(string){
				func(dir string) {
					commitIn(t, r.git, "pr.txt")(dir)
					r.git(dir, "push", "-q", "-u", "origin", "HEAD")
					r.refuseCommits(true)
					writeIn(t, "u.txt")(dir)
				},
				func(dir string) {
					during.record(r)(dir)
					_, err := os.Stat(filepath.Join(dir, "u.txt"))
					fileBack = err == nil
				},
			}
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			old := *r.job("j1")
			r.refuseCommits(false)
			r.prsOfBranch(pullRequestsOfBranch(41, "MERGED"))

			r.reply("j1", "cmsg_2")

			job := r.job("j1")
			if during.branch == old.BranchName || during.branch != job.BranchName {
				t.Fatalf("the turn ran on %q, want a fresh branch", during.branch)
			}
			if !fileBack || !r.remoteHas(job.BranchName, "u.txt") {
				t.Errorf("the uncommitted file: back in the folder %v, on the fresh branch on GitHub %v", fileBack, r.remoteHas(job.BranchName, "u.txt"))
			}
		})
	}
}

// Only a merged or closed PR of this job moves it: one opened after the job began, or one the job knows
// (a job begun by an older version). An old PR of another branch with the same name does not.
func TestOnlyTheJobsOwnMergedOrClosedPRMovesIt(t *testing.T) {
	for _, setup := range safetyNetSetups {
		for _, state := range []string{"MERGED", "CLOSED"} {
			t.Run(setup.name+", an old "+state+" PR of a branch with the same name", func(t *testing.T) {
				r := newFreshBranchRepo(t, setup.maxConcurrency)
				var during where
				var turnOnesFile bool
				r.agent.turns = []func(string){
					func(dir string) {
						r.git(dir, "checkout", "-q", "-b", "fix/typo")
						commitIn(t, r.git, "typo.txt")(dir)
					},
					func(dir string) {
						during.record(r)(dir)
						_, err := os.Stat(filepath.Join(dir, "typo.txt"))
						turnOnesFile = err == nil
					},
				}
				r.start("j1", "cmsg_1", models.AgentModeExecute)
				if branch := r.job("j1").BranchName; branch != "fix/typo" {
					t.Fatalf("the job is on %q, want fix/typo", branch)
				}
				r.prsOfBranch(pullRequestOfBranchOpenedAt(5, state, time.Now().AddDate(-1, 0, 0)))

				r.reply("j1", "cmsg_2")

				if during.branch != "fix/typo" || r.job("j1").BranchName != "fix/typo" || !turnOnesFile {
					t.Errorf("the turn ran on %q with turn one's file %v; want fix/typo with it", during.branch, turnOnesFile)
				}
				if message, _ := r.agent.lastTurn(); strings.Contains(message, "fresh branch") {
					t.Errorf("the agent was told of a fresh branch")
				}
			})
		}
		t.Run(setup.name+", the job's own PR, opened before an older version noted the job's start", func(t *testing.T) {
			r := newFreshBranchRepo(t, setup.maxConcurrency)
			var during where
			r.agent.turns = []func(string){writeIn(t, "fix.txt"), during.record(r)}
			openPRNow(r.safetyNetRepo, "41")
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			old := *r.job("j1")
			if !slices.ContainsFunc(old.PullRequests, func(known models.JobPullRequest) bool { return known.Number == 41 }) {
				t.Fatalf("the job does not know PR 41: %v", old.PullRequests)
			}
			r.advanceMain(old.BranchName)
			r.openPRs(`[]`)
			r.prsOfBranch(pullRequestOfBranchOpenedAt(41, "MERGED", old.StartedAt.Add(-time.Hour)))

			r.reply("j1", "cmsg_2")

			if during.branch == old.BranchName {
				t.Errorf("the turn ran on the old branch %q", during.branch)
			}
		})
	}
}

// Commits that are not on GitHub keep the job on its branch, also when its PR was merged: the turn runs
// there and the save goes on trying to push them. Once they are on GitHub, the next turn moves.
func TestCommitsNotOnGitHubKeepTheJobOnItsBranch(t *testing.T) {
	for _, setup := range safetyNetSetups {
		for _, uncommittedToo := range []bool{false, true} {
			name := setup.name + ", unpushed commits"
			if uncommittedToo {
				name += " and uncommitted files"
			}
			t.Run(name, func(t *testing.T) {
				r := newFreshBranchRepo(t, setup.maxConcurrency)
				var second, third where
				var unpushedInTurnTwo bool
				r.agent.turns = []func(string){
					func(dir string) {
						commitIn(t, r.git, "pr.txt")(dir)
						r.git(dir, "push", "-q", "-u", "origin", "HEAD")
						commitIn(t, r.git, "c2.txt")(dir)
						r.refuseEveryPush(true)
						if uncommittedToo {
							r.refuseCommits(true)
							writeIn(t, "u.txt")(dir)
						}
					},
					func(dir string) {
						second.record(r)(dir)
						_, err := os.Stat(filepath.Join(dir, "c2.txt"))
						unpushedInTurnTwo = err == nil
					},
					third.record(r),
				}
				r.start("j1", "cmsg_1", models.AgentModeExecute)
				old := *r.job("j1")
				r.refuseCommits(false)
				r.prsOfBranch(pullRequestsOfBranch(41, "MERGED"))

				r.reply("j1", "cmsg_2")

				if second.branch != old.BranchName || r.job("j1").BranchName != old.BranchName || !unpushedInTurnTwo {
					t.Errorf("turn two ran on %q with the unpushed commit %v; want %q with it", second.branch, unpushedInTurnTwo, old.BranchName)
				}
				r.refuseEveryPush(false)
				r.reply("j1", "cmsg_3")
				if third.branch == old.BranchName {
					t.Errorf("turn three still ran on the old branch, its work now on GitHub")
				}
				if !r.remoteHas(old.BranchName, "c2.txt") || (uncommittedToo && !r.remoteHas(old.BranchName, "u.txt")) {
					t.Errorf("the old branch's work did not reach GitHub")
				}
			})
		}
	}
}

// When git refuses the switch because it would overwrite a file it does not track, also an ignored one,
// the job stays on its branch, the file is untouched, and the turn runs. The safety net puts an
// untracked file away before a turn, and with one job at a time the switch to the job's branch already
// refuses such a file, so those are tried at the move itself.
func TestAFileTheSwitchWouldOverwriteKeepsTheJobOnItsBranch(t *testing.T) {
	for _, setup := range safetyNetSetups {
		for _, kind := range []string{"ignored", "untracked"} {
			for _, inATurn := range []bool{false, true} {
				if inATurn && (kind != "ignored" || setup.maxConcurrency == "1") {
					continue
				}
				name := setup.name + ", an " + kind + " file, at the move"
				if inATurn {
					name = setup.name + ", an " + kind + " file, in a turn"
				}
				t.Run(name, func(t *testing.T) {
					r := newFreshBranchRepo(t, setup.maxConcurrency)
					var during where
					r.agent.turns = []func(string){
						func(dir string) {
							if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("notes.txt\n"), 0o644); err != nil {
								t.Fatal(err)
							}
							r.git(dir, "add", ".gitignore")
							r.git(dir, "commit", "-q", "-m", "ignore notes")
							r.git(dir, "push", "-q", "-u", "origin", "HEAD")
						},
						during.record(r),
					}
					r.start("j1", "cmsg_1", models.AgentModeExecute)
					old := *r.job("j1")
					clone := t.TempDir()
					r.git(clone, "clone", "-q", r.remote, ".")
					r.git(clone, "merge", "-q", "--no-ff", "origin/"+old.BranchName, "-m", "Merge pull request #41")
					for name, content := range map[string]string{".gitignore": "", "notes.txt": "main\n", "shared.txt": "main\n"} {
						if err := os.WriteFile(filepath.Join(clone, name), []byte(content), 0o644); err != nil {
							t.Fatal(err)
						}
					}
					r.git(clone, "add", "-A")
					r.git(clone, "commit", "-q", "-m", "main tracks notes.txt and shared.txt")
					r.git(clone, "push", "-q", "origin", "main")
					r.prsOfBranch(pullRequestsOfBranch(41, "MERGED"))
					dir := r.folderOf("j1")
					file := map[string]string{"ignored": "notes.txt", "untracked": "shared.txt"}[kind]
					if err := os.WriteFile(filepath.Join(dir, file), []byte("LOCAL\n"), 0o644); err != nil {
						t.Fatal(err)
					}

					ranOn := old.BranchName
					if inATurn {
						r.reply("j1", "cmsg_2")
						ranOn = during.branch
					} else {
						job := *r.job("j1")
						if note := r.handler.startFreshBranchIfPRIsDone(&job, false); note != "" || job.BranchName != old.BranchName {
							t.Errorf("moved: note %q, job on %q", note, job.BranchName)
						}
					}

					if folderOn := r.git(dir, "branch", "--show-current"); ranOn != old.BranchName || folderOn != old.BranchName || r.job("j1").BranchName != old.BranchName {
						t.Errorf("the turn ran on %q, the folder is on %q; want %q", ranOn, folderOn, old.BranchName)
					}
					if content, _ := os.ReadFile(filepath.Join(dir, file)); string(content) != "LOCAL\n" {
						t.Errorf("%s is now %q", file, content)
					}
				})
			}
		}
	}
}

// A branch deleted on GitHub is seen also after an earlier fetch pruned git's copy of it.
func TestABranchDeletedOnGitHubIsSeenAfterAnEarlierPrune(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			r := newFreshBranchRepo(t, setup.maxConcurrency)
			var during where
			r.agent.turns = []func(string){writeIn(t, "fix.txt"), during.record(r)}
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			old := *r.job("j1")
			r.advanceMain(old.BranchName)
			r.git(r.remote, "branch", "-q", "-D", old.BranchName)
			r.git(r.repo, "fetch", "-q", "--prune", "origin")
			r.ghFails()

			r.reply("j1", "cmsg_2")

			if during.branch == old.BranchName || during.branch != r.job("j1").BranchName {
				t.Errorf("the turn ran on %q, the job is on %q; want a fresh branch", during.branch, r.job("j1").BranchName)
			}
			note := "The branch of this job was deleted on GitHub. You are on a fresh branch. The old branch was " + old.BranchName + "."
			if message, _ := r.agent.lastTurn(); !strings.Contains(message, note) {
				t.Errorf("the agent was not told %q", note)
			}
		})
	}
}

// The lookup before a turn has a time limit and is not retried: a gh that hangs or is rate limited
// keeps the job on its branch, and the turn starts.
func TestALookupThatHangsOrIsRateLimitedDoesNotHoldTheTurn(t *testing.T) {
	limit := clients.PullRequestLookupTimeout
	clients.PullRequestLookupTimeout = 2 * time.Second
	t.Cleanup(func() { clients.PullRequestLookupTimeout = limit })
	for _, setup := range safetyNetSetups {
		for kind, file := range map[string]string{"hangs": "gh-hangs", "is rate limited": "gh-rate-limited"} {
			t.Run(setup.name+", gh "+kind, func(t *testing.T) {
				r := newFreshBranchRepo(t, setup.maxConcurrency)
				var during where
				r.agent.turns = []func(string){writeIn(t, "fix.txt"), during.record(r)}
				r.start("j1", "cmsg_1", models.AgentModeExecute)
				old := *r.job("j1")
				r.prsOfBranch(pullRequestsOfBranch(41, "MERGED"))
				mark(t, filepath.Join(r.ghDir, file))
				lookupsBefore := r.prLookups()
				started := time.Now()

				r.reply("j1", "cmsg_2")

				if took := time.Since(started); took > 30*time.Second {
					t.Errorf("the turn took %s", took)
				}
				if during.branch != old.BranchName {
					t.Errorf("the turn ran on %q, want %q", during.branch, old.BranchName)
				}
				if got := r.prLookups() - lookupsBefore; got != 1 {
					t.Errorf("%d lookups, want 1", got)
				}
			})
		}
	}
}

// A squash-merged PR whose branch is gone, also from git's copy, still moves the job: GitHub keeps the
// PR's last commit, so the branch's commits are on GitHub.
func TestASquashMergedPRWhoseBranchIsGoneMovesTheJob(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			r := newFreshBranchRepo(t, setup.maxConcurrency)
			var during where
			r.agent.turns = []func(string){writeIn(t, "fix.txt"), during.record(r)}
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			old := *r.job("j1")
			head := r.git(r.repo, "rev-parse", "refs/heads/"+old.BranchName)
			clone := t.TempDir()
			r.git(clone, "clone", "-q", r.remote, ".")
			r.git(clone, "merge", "-q", "--squash", "origin/"+old.BranchName)
			r.git(clone, "commit", "-q", "-m", "Fix (#41)")
			r.git(clone, "push", "-q", "origin", "main")
			r.git(r.remote, "branch", "-q", "-D", old.BranchName)
			r.git(r.repo, "fetch", "-q", "--prune", "origin")
			r.prsOfBranch(fmt.Sprintf(`[{"number":41,"state":"MERGED","createdAt":%q,"headRefOid":%q,"isCrossRepository":false}]`, time.Now().UTC().Format(time.RFC3339), head))

			r.reply("j1", "cmsg_2")

			if during.branch == old.BranchName || during.branch != r.job("j1").BranchName {
				t.Errorf("the turn ran on %q, want a fresh branch", during.branch)
			}
		})
	}
}
