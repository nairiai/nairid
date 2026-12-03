package handlers

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nairid/clients"
	"nairid/models"
	"nairid/services"
)

// promptsAgent writes down what the tool got at each turn.
type promptsAgent struct {
	*turnScriptAgent
	mu       sync.Mutex
	messages []string
	systems  []string
}

func (a *promptsAgent) note(prompt, system string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.messages = append(a.messages, prompt)
	a.systems = append(a.systems, system)
}

func (a *promptsAgent) StartNewConversationWithProgress(
	ctx context.Context, prompt, system, workDir, effort string, timeout time.Duration, outboundDir string, progress services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	a.note(prompt, system)
	return a.turnScriptAgent.StartNewConversationWithProgress(ctx, prompt, system, workDir, effort, timeout, outboundDir, progress)
}

func (a *promptsAgent) ContinueConversationWithProgress(
	ctx context.Context, sessionID, prompt, system, workDir, effort string, timeout time.Duration, outboundDir string, progress services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	a.note(prompt, system)
	return a.turnScriptAgent.ContinueConversationWithProgress(ctx, sessionID, prompt, system, workDir, effort, timeout, outboundDir, progress)
}

// turn is the message and the system prompt of turn n, counted from 1.
func (a *promptsAgent) turn(t *testing.T, n int) (message, system string) {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.messages) < n {
		t.Fatalf("the tool ran %d turns, want at least %d", len(a.messages), n)
	}
	return a.messages[n-1], a.systems[n-1]
}

// recordPrompts gives r a handler whose tool writes down its prompts and then does what inner says.
func recordPrompts(t *testing.T, r *safetyNetRepo, inner *turnScriptAgent) *promptsAgent {
	t.Helper()
	agent := &promptsAgent{turnScriptAgent: inner}
	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return r.repo })
	r.handler, r.box = handlerWithOutbox(t, agent, gitClient)
	r.handler.appState.SetRepositoryContext(&models.RepositoryContext{IsRepoMode: true, RepoPath: r.repo})
	return agent
}

// prsPerBranch makes r's gh answer "pr list --head <branch>" with the PR set for that branch only.
func prsPerBranch(t *testing.T, r *safetyNetRepo) func(branch string, number int) {
	t.Helper()
	script := "#!/bin/sh\necho \"$*\" >> '" + filepath.Join(r.ghDir, "calls") + "'\n" +
		"if [ \"$1 $2\" = \"pr list\" ]; then\n" +
		"  head=''; prev=''\n" +
		"  for a in \"$@\"; do\n" +
		"    case \"$a\" in --head=*) head=\"${a#--head=}\";; esac\n" +
		"    if [ \"$prev\" = \"--head\" ]; then head=\"$a\"; fi\n" +
		"    prev=\"$a\"\n" +
		"  done\n" +
		"  f='" + r.ghDir + "'/prs-$(printf %s \"$head\" | tr / _).json\n" +
		"  if [ -f \"$f\" ]; then cat \"$f\"; else echo '[]'; fi\n" +
		"fi\n"
	if err := os.WriteFile(filepath.Join(r.ghDir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return func(branch string, number int) {
		body := fmt.Sprintf(`[{"number":%d,"url":"https://github.com/acme/api/pull/%d","createdAt":%q,"isCrossRepository":false}]`,
			number, number, time.Now().UTC().Format(time.RFC3339))
		if err := os.WriteFile(filepath.Join(r.ghDir, "prs-"+strings.ReplaceAll(branch, "/", "_")+".json"), []byte(body), 0o600); err != nil {
			t.Error(err)
		}
	}
}

// gitWrapper puts a git on PATH that runs script, which sees git's arguments as $1 and on, and then the
// real git.
func gitWrapper(t *testing.T, script string) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	body := "#!/bin/sh\n" + script + "\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// cutShortWithAPersonsCommit pushes a person's commit on f.txt to the job's branch, then leaves the job
// as a turn cut short with its own edit to f.txt.
func cutShortWithAPersonsCommit(t *testing.T, r *safetyNetRepo, jobID string) (branch, dir string) {
	t.Helper()
	job := r.job(jobID)
	branch, dir = job.BranchName, cmp.Or(job.WorktreePath, r.repo)
	other := t.TempDir()
	r.git(other, "clone", "-q", "--branch", branch, r.remote, ".")
	writeText(t, other, "f.txt", "remote\n")
	r.git(other, "add", "f.txt")
	r.git(other, "commit", "-q", "-m", "a person's commit")
	r.git(other, "push", "-q", "origin", branch)
	if _, err := r.handler.appState.ChangeJob(jobID, func(stored *models.JobData) {
		stored.UnsavedWork, stored.Status = true, models.JobStatusInProgress
	}); err != nil {
		t.Fatal(err)
	}
	writeText(t, dir, "f.txt", "interrupted\n")
	return branch, dir
}

// After a conflict moves the job to a new branch, the PR of its old branch is no longer the job's open
// PR. The agent is told once, in the turn's rules, and a PR it opens for the new branch gets its card.
// The old PR never gets a second card.
func TestAfterAConflictMoveTheOldPRIsNoLongerTheJobsPR(t *testing.T) {
	const oldPR, newPR = "https://github.com/acme/api/pull/41", "https://github.com/acme/api/pull/52"
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			inner := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, inner)
			agent := recordPrompts(t, r, inner)
			setPR := prsPerBranch(t, r)
			pushAndOpen := func(file string, number int) func(string) {
				return func(dir string) {
					writeText(t, dir, file, file+"\n")
					r.git(dir, "add", file)
					r.git(dir, "commit", "-q", "-m", "agent: "+file)
					r.git(dir, "push", "-q", "-u", "origin", "HEAD")
					setPR(r.git(dir, "branch", "--show-current"), number)
				}
			}
			inner.turns = []func(string){pushAndOpen("f.txt", 41), func(string) {}, pushAndOpen("g.txt", 52), func(string) {}}

			if first := r.start("j1", "cmsg_1", models.AgentModeExecute); len(first) != 1 || first[0] != "Agent opened a [pull request]("+oldPR+")" {
				t.Fatalf("turn 1 notices %q, want the card of the agent's PR", first)
			}
			oldBranch, _ := cutShortWithAPersonsCommit(t, r, "j1")

			second := r.reply("j1", "cmsg_2")
			job := r.job("j1")
			moved := job.BranchName
			if moved == oldBranch {
				t.Fatalf("the job stayed on %s", oldBranch)
			}
			if want := "Work saved on branch " + moved + ". No PR is open."; len(second) != 1 || second[0] != want {
				t.Errorf("turn 2 notices %q, want %q", second, want)
			}
			if job.PullRequestID != "" {
				t.Errorf("the job still counts PR #%s of its old branch as its open PR", job.PullRequestID)
			}
			if len(job.PullRequests) != 1 || job.PullRequests[0].URL != oldPR {
				t.Errorf("known PRs %+v, want the old PR kept, so it never gets a second card", job.PullRequests)
			}
			note := fmt.Sprintf(pullConflictNote, oldBranch)
			message, system := agent.turn(t, 2)
			if !strings.Contains(message, note) {
				t.Errorf("turn 2: the agent's message does not carry %q:\n%s", note, message)
			}
			if strings.Contains(message+system, "The open PR of this job") {
				t.Errorf("turn 2: the agent is still told the old PR is the job's:\n%s\n%s", message, system)
			}

			if third := r.reply("j1", "cmsg_3"); len(third) != 1 || third[0] != "Agent opened a [pull request]("+newPR+")" {
				t.Errorf("turn 3 notices %q, want the card of the agent's new PR", third)
			}
			if message, system := agent.turn(t, 3); strings.Contains(message+system, "fresh branch") {
				t.Errorf("turn 3: the agent is told again that it moved:\n%s\n%s", message, system)
			}
			if fourth := r.reply("j1", "cmsg_4"); len(fourth) != 0 {
				t.Errorf("turn 4 notices %q, want none", fourth)
			}
			if _, system := agent.turn(t, 4); !strings.Contains(system, "The open PR of this job: "+newPR) {
				t.Errorf("turn 4: the agent is not told its new PR:\n%s", system)
			}
		})
	}
}

// With one job at a time, commits on the local default branch that conflict with new commits on GitHub's
// default branch are kept under nairid's refs, the local default branch becomes GitHub's, and the turn
// runs. Nothing is pushed to the default branch.
func TestALocalDefaultBranchThatConflictsWithGitHubsDoesNotStopTheJob(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	ran := false
	agent.turns = []func(string){
		func(dir string) {
			// Against its rules, the agent commits on the default branch.
			r.git(dir, "checkout", "-q", "main")
			writeText(t, dir, "f.txt", "the agent's\n")
			r.git(dir, "add", "f.txt")
			r.git(dir, "commit", "-q", "-m", "agent on main")
		},
		func(string) { ran = true },
	}
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	agentsCommit := r.git(r.repo, "rev-parse", "refs/heads/main")

	other := t.TempDir()
	r.git(other, "clone", "-q", r.remote, ".")
	writeText(t, other, "f.txt", "a person's\n")
	r.git(other, "add", "f.txt")
	r.git(other, "commit", "-q", "-m", "a person's commit on main")
	r.git(other, "push", "-q", "origin", "main")
	githubMain := r.git(r.remote, "rev-parse", "refs/heads/main")

	err := r.handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_2"))
	notices := r.noticesOf("cmsg_2")
	if err != nil {
		t.Fatalf("the turn failed, the thread gets %q", errorMessageText(err))
	}
	if !ran {
		t.Error("the agent's turn did not run")
	}
	for _, notice := range notices {
		if strings.Contains(notice, "nairid encountered error") {
			t.Errorf("the thread got %q", notice)
		}
	}
	if got := r.git(r.remote, "rev-parse", "refs/heads/main"); got != githubMain {
		t.Error("GitHub's default branch moved")
	}
	if got := r.git(r.repo, "rev-parse", "refs/heads/main"); got != githubMain {
		t.Errorf("the local default branch is at %s, want GitHub's %s", got, githubMain)
	}
	onGitHub := r.git(r.remote, "branch", "--contains", agentsCommit) != ""
	kept := r.git(r.repo, "for-each-ref", "--contains", agentsCommit, "--format=%(refname)", clients.KeptRefs) != ""
	if !onGitHub && !kept {
		t.Error("the agent's commit on the default branch is neither on GitHub nor under nairid's kept refs")
	}
}

// A pull that stops and cannot be undone leaves the job's turns waiting, with one plain text for the
// thread and never the text that closes a job. The job's work stays counted as not on GitHub. Once the
// folder is fixed, the next message runs on the job's own work.
func TestAPullThatCannotBeUndoneMakesTheJobWaitAndIsToldOnce(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			j := newPullConflictJob(t, setup.maxConcurrency, "f.txt", true)
			broken := filepath.Join(t.TempDir(), "broken")
			mark(t, broken)
			gitWrapper(t, "if [ \"$1 $2\" = \"rebase --abort\" ] && [ -f '"+broken+"' ]; then exit 1; fi")
			runTurn := func(id string) []string {
				j.r.handler.runTurn("j1", id, func(ctx context.Context) error {
					return j.r.handler.handleUserMessage(ctx, followUpTo("j1", id))
				})
				return j.r.noticesOf(id)
			}

			for turn, id := range []string{"cmsg_2", "cmsg_3", "cmsg_4"} {
				notices := runTurn(id)
				if turn == 0 && (len(notices) != 1 || notices[0] != pullNotUndoneNotice()) {
					t.Errorf("turn 2 notices %q, want once %q", notices, pullNotUndoneNotice())
				}
				if turn > 0 && len(notices) != 0 {
					t.Errorf("turn %d notices %q, want none", turn+2, notices)
				}
				if !j.r.job("j1").UnsavedWork {
					t.Errorf("turn %d: the job's work no longer counts as not on GitHub", turn+2)
				}
			}
			j.mu.Lock()
			ran := len(j.seen)
			j.mu.Unlock()
			if ran != 0 {
				t.Errorf("the agent ran %d turns in a folder in the middle of a pull", ran)
			}

			if err := os.Remove(broken); err != nil {
				t.Fatal(err)
			}
			notices := runTurn("cmsg_5")
			moved := j.r.job("j1").BranchName
			if want := "Work saved on branch " + moved + ". No PR is open."; len(notices) != 1 || notices[0] != want {
				t.Errorf("after the fix, notices %q, want %q", notices, want)
			}
			if got := j.onGitHub(moved, "f.txt"); got != "interrupted\n" {
				t.Errorf("f.txt on GitHub's %s = %q, want the job's work", moved, got)
			}
			if j.inRebase() {
				t.Error("the folder is still in the middle of a rebase")
			}
			if stash := j.r.git(j.r.repo, "stash", "list"); stash != "" {
				t.Errorf("work went to the stash list: %q", stash)
			}
		})
	}
}

// A look-only follow-up runs the same git commands as before the conflict handling: its branch is
// never on GitHub, so its pull fails without a rebase, and nairid does not ask git about one.
func TestALookOnlyFollowUpDoesNotAskGitAboutAStoppedPull(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			r.start("j1", "cmsg_1", models.AgentModeAsk)
			calls := filepath.Join(t.TempDir(), "calls")
			gitWrapper(t, "echo \"$*\" >> '"+calls+"'")

			r.reply("j1", "cmsg_2")

			ran, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(ran), "--git-path rebase-") {
				t.Errorf("a look-only follow-up asked git whether a pull stopped:\n%s", ran)
			}
		})
	}
}

// A job folder git cannot read is not pulled, and its files stay in it, as the thread is told, so the
// agent finds them at its next turn.
func TestAJobFolderThatStaysUnreadableKeepsTheJobsFilesInIt(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	var found string
	agent.turns = []func(string){
		func(dir string) { writeText(t, dir, "f.txt", "base\n") },
		func(dir string) { writeText(t, dir, "turn2.txt", "turn 2\n") },
		func(dir string) {
			content, _ := os.ReadFile(filepath.Join(dir, "turn2.txt"))
			found = string(content)
		},
	}
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	dir := r.job("j1").WorktreePath
	gitWrapper(t, "if [ \"$1 $2 $3\" = \"rev-list --count HEAD\" ]; then exit 128; fi")

	second := r.reply("j1", "cmsg_2")
	want := "Nairi could not save this work to GitHub: git failed. It is still in the agent's folder. Mention the agent in this thread and ask it to push the work."
	if len(second) != 1 || second[0] != want {
		t.Errorf("turn 2 notices %q, want %q", second, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "turn2.txt")); err != nil {
		t.Errorf("the thread was told the work is still in the folder, but it is not: %v", err)
	}
	r.reply("j1", "cmsg_3")
	if found != "turn 2\n" {
		t.Errorf("turn 3: the agent found %q in turn2.txt, want its turn 2 work", found)
	}
	if refs := r.setAside("j1"); refs != "" {
		t.Errorf("the job's files were set aside: %s", refs)
	}
}

// #274's promise, kept by the safety net instead of `git pull --autostash`: the edits a turn cut short
// left, one staged and one not, never block the job's next message, also when its branch on GitHub moved
// on. The agent finds its edits and the new commit, and nothing goes to the stash list.
func TestACutShortTurnsEditsNeverBlockTheNextMessage(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			found := map[string]string{}
			agent.turns = []func(string){
				func(dir string) { writeText(t, dir, "tracked.txt", "v1\n") },
				func(dir string) {
					for _, name := range []string{"tracked.txt", "README.md", "remote.txt"} {
						content, _ := os.ReadFile(filepath.Join(dir, name))
						found[name] = string(content)
					}
				},
			}
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			job := r.job("j1")
			dir := cmp.Or(job.WorktreePath, r.repo)
			other := t.TempDir()
			r.git(other, "clone", "-q", "--branch", job.BranchName, r.remote, ".")
			writeText(t, other, "remote.txt", "remote\n")
			r.git(other, "add", "remote.txt")
			r.git(other, "commit", "-q", "-m", "remote change")
			r.git(other, "push", "-q", "origin", job.BranchName)
			if _, err := r.handler.appState.ChangeJob("j1", func(stored *models.JobData) {
				stored.UnsavedWork, stored.Status = true, models.JobStatusInProgress
			}); err != nil {
				t.Fatal(err)
			}
			writeText(t, dir, "tracked.txt", "v2-interrupted\n")
			writeText(t, dir, "README.md", "staged\n")
			r.git(dir, "add", "README.md")

			if err := r.handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_2")); err != nil {
				t.Fatalf("the next message failed, the thread gets %q", errorMessageText(err))
			}
			r.noticesOf("cmsg_2")
			for name, want := range map[string]string{"tracked.txt": "v2-interrupted\n", "README.md": "staged\n", "remote.txt": "remote\n"} {
				if found[name] != want {
					t.Errorf("the agent found %q in %s, want %q", found[name], name, want)
				}
			}
			if stash := r.git(r.repo, "stash", "list"); stash != "" {
				t.Errorf("work went to the stash list: %q", stash)
			}
		})
	}
}
