package handlers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nairid/clients"
	"nairid/core"
	"nairid/internal/testsupport"
	"nairid/models"
	"nairid/services"
	"nairid/usecases"
)

// turnScriptAgent does to the job's folder what its turn function says, once per turn.
type turnScriptAgent struct {
	services.CLIAgent
	repo  string
	mu    sync.Mutex
	turns []func(dir string)
	done  int
	// failFirstTurn ends the first turn with this error before the tool has a session.
	failFirstTurn error
	// calls are the tool calls that each turn finishes.
	calls [][]services.ToolCall
}

func (a *turnScriptAgent) finishCalls(ctx context.Context) {
	a.mu.Lock()
	var calls []services.ToolCall
	if a.done < len(a.calls) {
		calls = a.calls[a.done]
	}
	a.mu.Unlock()
	if onLine := services.OnEachLine(ctx, nil, nil, func([]byte) []services.ToolCall { return calls }); onLine != nil {
		onLine(nil)
	}
}

func (a *turnScriptAgent) turn(workDir string) (*services.CLIAgentResult, error) {
	a.mu.Lock()
	var act func(string)
	if a.done < len(a.turns) {
		act = a.turns[a.done]
	}
	a.done++
	first := a.done == 1
	a.mu.Unlock()
	if act != nil {
		act(cmp.Or(workDir, a.repo))
	}
	if first && a.failFirstTurn != nil {
		return nil, a.failFirstTurn
	}
	return &services.CLIAgentResult{Output: "done", SessionID: "session-1"}, nil
}

func (a *turnScriptAgent) StartNewConversationWithProgress(
	ctx context.Context, _, _, workDir, _ string, _ time.Duration, _ string, _ services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	a.finishCalls(ctx)
	return a.turn(workDir)
}

func (a *turnScriptAgent) ContinueConversationWithProgress(
	ctx context.Context, _, _, _, workDir, _ string, _ time.Duration, _ string, _ services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	a.finishCalls(ctx)
	return a.turn(workDir)
}

func (a *turnScriptAgent) Model() string     { return "" }
func (a *turnScriptAgent) AgentName() string { return "claude" }

type safetyNetRepo struct {
	t       *testing.T
	git     func(dir string, args ...string) string
	remote  string
	repo    string
	handler *MessageHandler
	box     *outbox
	ghDir   string
}

// newSafetyNetRepo gives a handler on a clone of a local bare remote, with a gh on PATH that
// answers "pr list" with the file prs.json and writes down every call.
func newSafetyNetRepo(t *testing.T, maxConcurrency string, agent *turnScriptAgent) *safetyNetRepo {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AGENT_EXEC_USER", "")
	t.Setenv("MAX_CONCURRENCY", maxConcurrency)
	git := gitWithoutUserConfig(t)
	r := &safetyNetRepo{t: t, git: git, remote: t.TempDir(), repo: t.TempDir(), ghDir: t.TempDir()}
	testsupport.RepoOnBareRemote(t, r.remote, r.repo)
	r.openPRs(`[]`)
	script := "#!/bin/sh\necho \"$*\" >> '" + filepath.Join(r.ghDir, "calls") + "'\n" +
		"case \"$1 $2\" in \"pr list\") cat '" + filepath.Join(r.ghDir, "prs.json") + "' ;;\n" +
		"\"api graphql\") cat '" + r.ghDir + "/view-'\"$(echo \"${5#url=}\" | tr / _)\" ;; esac\n"
	testsupport.WriteScript(t, filepath.Join(r.ghDir, "gh"), script)
	t.Setenv("PATH", r.ghDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	agent.repo = r.repo
	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return r.repo })
	r.handler, r.box = handlerWithOutbox(t, agent, gitClient)
	r.handler.appState.SetRepositoryContext(&models.RepositoryContext{IsRepoMode: true, RepoPath: r.repo})
	return r
}

func (r *safetyNetRepo) openPRs(answer string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.ghDir, "prs.json"), []byte(answer), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *safetyNetRepo) ghCalls() string {
	calls, _ := os.ReadFile(filepath.Join(r.ghDir, "calls"))
	return string(calls)
}

func (r *safetyNetRepo) refuseEveryPush(refuse bool) {
	r.t.Helper()
	hook := filepath.Join(r.remote, "hooks", "pre-receive")
	if !refuse {
		_ = os.Remove(hook)
		return
	}
	testsupport.WriteScript(r.t, hook, "#!/bin/sh\necho 'pushes are closed' >&2\nexit 1\n")
}

// setAside lists the refs of work nairid set aside for owner.
func (r *safetyNetRepo) setAside(owner string) string {
	return r.git(r.repo, "for-each-ref", "--format=%(refname)", clients.SetAsideRefs+owner+"/")
}

func (r *safetyNetRepo) remoteHas(branch, file string) bool {
	return exec.Command("git", "-C", r.remote, "cat-file", "-e", "refs/heads/"+branch+":"+file).Run() == nil
}

func (r *safetyNetRepo) remoteBranches() string {
	return r.git(r.remote, "for-each-ref", "--format=%(refname) %(objectname)")
}

func (r *safetyNetRepo) job(jobID string) *models.JobData {
	r.t.Helper()
	job, exists := r.handler.appState.GetJobData(jobID)
	if !exists {
		r.t.Fatalf("job %s is gone", jobID)
	}
	return job
}

func (r *safetyNetRepo) start(jobID, processedMessageID string, mode models.AgentMode) []string {
	r.t.Helper()
	msg := startOf(jobID, processedMessageID)
	payload := msg.Payload.(models.StartConversationPayload)
	payload.Mode = mode
	msg.Payload = payload
	if err := r.handler.handleStartConversation(context.Background(), msg); err != nil {
		r.t.Fatalf("start: %v", err)
	}
	return r.noticesOf(processedMessageID)
}

func (r *safetyNetRepo) reply(jobID, processedMessageID string) []string {
	r.t.Helper()
	if err := r.handler.handleUserMessage(context.Background(), followUpTo(jobID, processedMessageID)); err != nil {
		r.t.Fatalf("follow-up: %v", err)
	}
	return r.noticesOf(processedMessageID)
}

func (o *outbox) typesInOrder() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	var types []string
	for _, msg := range o.messages {
		types = append(types, msg.Type)
	}
	return strings.Join(types, " ")
}

// noticesOf waits until the queue has handed over what the turn sent.
func (r *safetyNetRepo) noticesOf(processedMessageID string) []string {
	r.box.flush()
	var texts []string
	for _, msg := range r.box.ofType(models.MessageTypeSystemMessage) {
		if payload, ok := msg.Payload.(models.SystemMessagePayload); ok && payload.ProcessedMessageID == processedMessageID {
			texts = append(texts, payload.Message)
		}
	}
	return texts
}

func writeIn(t *testing.T, name string) func(dir string) {
	return func(dir string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
			t.Error(err)
		}
	}
}

func commitIn(t *testing.T, git func(string, ...string) string, name string) func(dir string) {
	return func(dir string) {
		writeIn(t, name)(dir)
		git(dir, "add", name)
		git(dir, "commit", "-q", "-m", "agent: "+name)
	}
}

var safetyNetSetups = []struct{ name, maxConcurrency string }{
	{"one job at a time", "1"},
	{"several jobs at a time", "2"},
}

func TestAfterATurnTheWorkIsSavedAndTheThreadIsToldWhere(t *testing.T) {
	for _, setup := range safetyNetSetups {
		for _, mode := range mayChangeCodeModes {
			t.Run(setup.name+", mode "+string(mode), func(t *testing.T) {
				agent := &turnScriptAgent{}
				r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
				agent.turns = []func(string){writeIn(t, "fix.txt")}
				mainBefore := r.git(r.remote, "rev-parse", "refs/heads/main")

				notices := r.start("j1", "cmsg_1", mode)

				job := r.job("j1")
				if want := []string{"Work saved on branch " + job.BranchName + ". No PR is open."}; strings.Join(notices, "|") != strings.Join(want, "|") {
					t.Errorf("notices %q, want %q", notices, want)
				}
				if !r.remoteHas(job.BranchName, "fix.txt") {
					t.Errorf("the work is not on %s on the remote", job.BranchName)
				}
				if got := r.git(r.remote, "rev-parse", "refs/heads/main"); got != mainBefore {
					t.Errorf("the default branch moved")
				}
				if calls := r.ghCalls(); strings.Contains(calls, "pr create") || strings.Contains(calls, "pr edit") {
					t.Errorf("nairid opened or edited a PR: %q", calls)
				}
				if job.UnsavedWork {
					t.Errorf("stored unsaved_work true; want false")
				}
				if order := r.box.typesInOrder(); strings.Index(order, models.MessageTypeAssistantMessage) > strings.Index(order, models.MessageTypeSystemMessage) {
					t.Errorf("the answer was not sent before the notice: %s", order)
				}
			})
		}
	}
}

func TestATurnThatLeavesNothingUnsavedPostsNothing(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			before := r.remoteBranches()

			if notices := r.start("j1", "cmsg_1", models.AgentModeExecute); len(notices) != 0 {
				t.Errorf("notices %q, want none", notices)
			}
			if after := r.remoteBranches(); after != before {
				t.Errorf("the remote changed: %q", after)
			}
		})
	}
}

func TestEachKindOfUnsavedWorkEndsOnGitHubOnABranchThatIsNotTheDefault(t *testing.T) {
	for _, setup := range safetyNetSetups {
		cases := []struct {
			name string
			act  func(git func(string, ...string) string) func(string)
			file string
		}{
			{"edit only", func(func(string, ...string) string) func(string) { return writeIn(t, "a.txt") }, "a.txt"},
			{"edit and commit", func(git func(string, ...string) string) func(string) { return commitIn(t, git, "b.txt") }, "b.txt"},
			{"commit on the default branch", func(git func(string, ...string) string) func(string) {
				return func(dir string) {
					git(dir, "checkout", "-q", "--ignore-other-worktrees", "main")
					commitIn(t, git, "c.txt")(dir)
				}
			}, "c.txt"},
			{"commit on no branch", func(git func(string, ...string) string) func(string) {
				return func(dir string) {
					git(dir, "checkout", "-q", "--detach")
					commitIn(t, git, "d.txt")(dir)
				}
			}, "d.txt"},
			{"commit on its own branch", func(git func(string, ...string) string) func(string) {
				return func(dir string) {
					git(dir, "checkout", "-q", "-b", "fix/x")
					commitIn(t, git, "e.txt")(dir)
				}
			}, "e.txt"},
		}
		for _, c := range cases {
			t.Run(setup.name+", "+c.name, func(t *testing.T) {
				agent := &turnScriptAgent{}
				r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
				agent.turns = []func(string){c.act(r.git)}
				mainBefore := r.git(r.remote, "rev-parse", "refs/heads/main")

				notices := r.start("j1", "cmsg_1", models.AgentModeExecute)

				job := r.job("j1")
				if job.BranchName == "main" || !r.remoteHas(job.BranchName, c.file) {
					t.Fatalf("the job's branch %q on the remote lacks %s", job.BranchName, c.file)
				}
				if c.name == "commit on its own branch" && job.BranchName != "fix/x" {
					t.Errorf("stored branch %q, want fix/x", job.BranchName)
				}
				if got := r.git(r.remote, "rev-parse", "refs/heads/main"); got != mainBefore {
					t.Errorf("the default branch moved")
				}
				if want := "Work saved on branch " + job.BranchName + ". No PR is open."; len(notices) != 1 || notices[0] != want {
					t.Errorf("notices %q, want %q", notices, want)
				}
			})
		}
	}
}

func TestAPullRequestTheAgentOpenedGetsOneCardAndThenCommitLines(t *testing.T) {
	const url = "https://github.com/acme/api/pull/41"
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			agent.turns = []func(string){
				func(dir string) {
					commitIn(t, r.git, "fix.txt")(dir)
					r.git(dir, "push", "-q", "-u", "origin", "HEAD")
					r.openPRs(`[{"number":41,"url":"` + url + `","createdAt":"` + time.Now().UTC().Format(time.RFC3339) + `","isCrossRepository":false}]`)
				},
				writeIn(t, "more.txt"),
				func(string) {},
			}

			first := r.start("j1", "cmsg_1", models.AgentModeExecute)
			second := r.reply("j1", "cmsg_2")
			third := r.reply("j1", "cmsg_3")

			if want := "Agent opened a [pull request](" + url + ")"; len(first) != 1 || first[0] != want {
				t.Errorf("first turn: %q, want only %q", first, want)
			}
			if len(second) != 1 || !strings.HasPrefix(second[0], "New commit added: [") || !strings.HasSuffix(second[0], " in [#41]("+url+")") {
				t.Errorf("second turn: %q, want one New commit added line for #41", second)
			}
			if len(third) != 0 {
				t.Errorf("third turn left nothing unsaved but posted %q", third)
			}
			job := r.job("j1")
			if job.PullRequestID != "41" || len(job.PullRequests) != 1 || job.PullRequests[0].URL != url {
				t.Errorf("stored PR %q %+v, want #41", job.PullRequestID, job.PullRequests)
			}
		})
	}
}

func TestAPullRequestOlderThanTheJobGetsNoCard(t *testing.T) {
	const url = "https://github.com/acme/api/pull/1"
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	agent.turns = []func(string){writeIn(t, "fix.txt")}
	r.openPRs(`[{"number":1,"url":"` + url + `","createdAt":"2020-01-01T00:00:00Z","isCrossRepository":false}]`)

	notices := r.start("j1", "cmsg_1", models.AgentModeExecute)

	if len(notices) != 1 || !strings.HasPrefix(notices[0], "New commit added: [") || !strings.HasSuffix(notices[0], " in [#1]("+url+")") {
		t.Errorf("notices %q, want one New commit added line and no card", notices)
	}
}

// A job of nairid 0.0.142 that has its PR in pull_request_id gets no second card.
func TestAPullRequestFromTheOlderVersionGetsNoSecondCard(t *testing.T) {
	const url = "https://github.com/acme/api/pull/42"
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	agent.turns = []func(string){func(string) {}, writeIn(t, "more.txt")}
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	job := r.job("j1")
	job.PullRequestID, job.PullRequests, job.StartedAt = "42", nil, time.Now()
	if err := r.handler.appState.UpdateJobData("j1", *job); err != nil {
		t.Fatal(err)
	}
	if _, err := r.handler.appState.ChangeJob("j1", func(stored *models.JobData) {
		stored.PullRequests = []models.JobPullRequest{{Number: 42, URL: url}}
	}); err != nil {
		t.Fatal(err)
	}
	r.openPRs(`[{"number":42,"url":"` + url + `","createdAt":"` + time.Now().Add(-time.Hour).UTC().Format(time.RFC3339) + `","isCrossRepository":false}]`)

	notices := r.reply("j1", "cmsg_2")

	if len(notices) != 1 || strings.Contains(notices[0], "Agent opened") {
		t.Errorf("notices %q, want one New commit added line", notices)
	}
}

func TestARefusedPushIsReportedAndTheNextTurnStillHasTheFiles(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			var found bool
			agent.turns = []func(string){
				writeIn(t, "fix.txt"),
				func(dir string) { _, err := os.Stat(filepath.Join(dir, "fix.txt")); found = err == nil },
			}
			r.refuseEveryPush(true)

			first := r.start("j1", "cmsg_1", models.AgentModeExecute)

			if len(first) != 1 || !strings.HasPrefix(first[0], "Nairi could not save this work to GitHub: ") ||
				!strings.HasSuffix(first[0], ". It is still in the agent's folder. Mention the agent in this thread and ask it to push the work.") ||
				strings.Contains(first[0], "\n") {
				t.Fatalf("notices %q, want the one-line could-not-save notice", first)
			}
			if !r.job("j1").UnsavedWork {
				t.Errorf("the job does not say its work is unsaved")
			}

			r.refuseEveryPush(false)
			second := r.reply("j1", "cmsg_2")

			if !found {
				t.Errorf("the next turn did not find the file")
			}
			job := r.job("j1")
			if !r.remoteHas(job.BranchName, "fix.txt") {
				t.Errorf("the work is still not on GitHub after the next turn: %q", second)
			}
		})
	}
}

func TestALookOnlyJobCommitsAndPushesNothing(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			agent.turns = []func(string){commitIn(t, r.git, "a.txt"), writeIn(t, "b.txt")}
			before := r.remoteBranches()

			first := r.start("j1", "cmsg_1", models.AgentModeAsk)
			second := r.reply("j1", "cmsg_2")
			job := r.job("j1")
			writeIn(t, "c.txt")(cmp.Or(job.WorktreePath, r.repo))
			r.handler.saveUnfinishedWork(*job)

			if after := r.remoteBranches(); after != before {
				t.Errorf("a look-only job changed the remote: %q", after)
			}
			if want := "This is a look-only job, but the agent made a commit on branch " + job.BranchName + "."; len(first) != 1 || first[0] != want || len(second) != 0 {
				t.Errorf("notices %q %q, want only %q", first, second, want)
			}
			if r.setAside(usecases.NoJob) == "" {
				t.Errorf("the files were not set aside")
			}
		})
	}
}

// A file a person put into a job's folder, while the folder sits on the branch of a job whose last turn
// ended clean, is no job's work. With one job at a time the folder is the clone every job shares.
func TestAFilePutIntoTheFolderByHandIsNeverPushed(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			agent.turns = []func(string){writeIn(t, "fix.txt"), func(string) {}}
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			writeIn(t, "by-hand.txt")(cmp.Or(r.job("j1").WorktreePath, r.repo))

			r.reply("j1", "cmsg_2")

			job := r.job("j1")
			if r.remoteHas(job.BranchName, "by-hand.txt") {
				t.Errorf("a file put in by hand was pushed")
			}
			if r.setAside(usecases.NoJob) == "" {
				t.Errorf("the file was not set aside")
			}
		})
	}
}

func TestWorkOfAnotherJobThatCannotBeSavedComesBackAtItsNextTurn(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	var seenByB, seenByA bool
	agent.turns = []func(string){
		writeIn(t, "a.txt"),
		func(dir string) { _, err := os.Stat(filepath.Join(dir, "a.txt")); seenByB = err == nil },
		func(dir string) { _, err := os.Stat(filepath.Join(dir, "a.txt")); seenByA = err == nil },
	}
	preCommit := filepath.Join(r.repo, ".git", "hooks", "pre-commit")
	testsupport.WriteScript(t, preCommit, "#!/bin/sh\nexit 1\n")
	r.start("j1", "cmsg_1", models.AgentModeExecute)

	r.start("j2", "cmsg_2", models.AgentModeExecute)
	if r.setAside("j1") == "" {
		t.Errorf("job 1 files are not set aside under its id")
	}
	if err := os.Remove(preCommit); err != nil {
		t.Fatal(err)
	}
	r.reply("j1", "cmsg_3")

	if seenByB {
		t.Errorf("job 2 ran with job 1's files")
	}
	if !seenByA {
		t.Errorf("job 1's next turn did not get its files back")
	}
	if !r.remoteHas(r.job("j1").BranchName, "a.txt") {
		t.Errorf("job 1's work is not on GitHub after its next turn")
	}
	if notices := r.noticesOf("cmsg_1"); len(notices) != 1 || !strings.HasPrefix(notices[0], "Nairi could not save") {
		t.Errorf("job 1's thread got %q, want the could-not-save notice once, from its own turn", notices)
	}
}

func TestAStopBeforeTheToolHasASessionSavesBeforeTheFolderIsRemoved(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	branch, worktree, err := r.handler.gitUseCase.PrepareForNewConversationWithWorktree("j1", "")
	if err != nil {
		t.Fatal(err)
	}
	writeIn(t, "fix.txt")(worktree)
	job := models.JobData{JobID: "j1", Mode: models.AgentModeExecute, BranchName: branch, WorktreePath: worktree, ProcessedMessageID: "cmsg_1"}

	err = r.handler.finishStoppedTurn(job, nil, nil)

	if _, stopped := core.IsTurnStopped(err); !stopped {
		t.Fatalf("err = %v, want the turn stopped", err)
	}
	if !r.remoteHas(branch, "fix.txt") {
		t.Errorf("the work was not saved before the folder went")
	}
	if _, err := os.Stat(worktree); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the job's folder is still there: %v", err)
	}
	if lookups := strings.Count(r.ghCalls(), "pr list"); lookups != 1 {
		t.Errorf("GitHub was asked for the PR %d times, want once: the work is saved once", lookups)
	}
}

func TestAnAgentWithNoRepositoryGetsNoSaveAndNoNotice(t *testing.T) {
	agent := &turnScriptAgent{turns: []func(string){func(string) {}}}
	handler, box := handlerWithOutbox(t, agent, nil)

	if err := handler.handleStartConversation(context.Background(), startOf("j1", "cmsg_1")); err != nil {
		t.Fatal(err)
	}
	box.flush()

	if notices := box.ofType(models.MessageTypeSystemMessage); len(notices) != 0 {
		t.Errorf("notices %v, want none", notices)
	}
}

func TestABranchNameInATextIsShownOnlyWhenItIsAPlainGitName(t *testing.T) {
	cases := map[string]string{
		"nairid/fix-login_2.0": "Work saved on branch nairid/fix-login_2.0. No PR is open.",
		"fix/<!here>`x`|y":     "Work saved on another branch. No PR is open.",
		"a@b\nc":               "Work saved on another branch. No PR is open.",
		"@@@.":                 "Work saved on another branch. No PR is open.",
		"":                     "Work saved on another branch. No PR is open.",
	}
	for name, want := range cases {
		if got := workSavedNotice(name, true, false); got != want {
			t.Errorf("%q gave %q, want %q", name, got, want)
		}
	}
}

// The reason in a thread is one nairid chose. Git's text, with its addresses and hook output, stays in
// the log.
func TestTheReasonAWorkCouldNotBeSavedIsAFixedWording(t *testing.T) {
	gitText := errors.New("exit status 1\nOutput: To https://user:secret@github.com/acme/api\n ! [remote rejected] <!here> -> x")
	cases := map[error]string{
		fmt.Errorf("%w: %w", usecases.ErrPushRefused, gitText):   "the push was refused",
		fmt.Errorf("%w: %w", usecases.ErrCommitRefused, gitText): "the commit was refused",
		fmt.Errorf("%w: %w", usecases.ErrWorkNotStaged, gitText): "the files could not be added",
		gitText: "git failed",
	}
	for err, reason := range cases {
		if got := couldNotSaveNotice(err); got != fmt.Sprintf(couldNotSaveText, reason) {
			t.Errorf("got %q, want the reason %q", got, reason)
		}
	}
}

func TestTheSaveIsTriedOnceMoreBeforeAJobEnds(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	branch, worktree, err := r.handler.gitUseCase.PrepareForNewConversationWithWorktree("j1", "")
	if err != nil {
		t.Fatal(err)
	}
	writeIn(t, "fix.txt")(worktree)
	if err := r.handler.appState.UpdateJobData("j1", models.JobData{
		JobID: "j1", Mode: models.AgentModeExecute, BranchName: branch, WorktreePath: worktree, ClaudeSessionID: "session-1",
		PullRequestID: "none", Status: models.JobStatusCompleted, UnsavedWork: true, LastTurnAt: time.Now().Add(-26 * time.Hour),
		UpdatedAt: time.Now().Add(-26 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	if err := r.handler.checkJobIdleness("j1", *r.job("j1")); err != nil {
		t.Fatal(err)
	}

	if _, exists := r.handler.appState.GetJobData("j1"); exists {
		t.Fatalf("the job did not end")
	}
	if !r.remoteHas(branch, "fix.txt") {
		t.Errorf("the work was not saved before the job ended")
	}
}

// After a push, the job stores the pushed branch before the PR lookup, the slow GitHub call that
// follows. So a stop during the lookup leaves the pushed branch stored, and the next turn finds it.
func TestThePushedBranchIsStoredBeforeThePRLookup(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			agent.turns = []func(string){func(dir string) {
				r.git(dir, "checkout", "-q", "--ignore-other-worktrees", "main")
				commitIn(t, r.git, "c.txt")(dir)
			}}
			started, goOn := filepath.Join(r.ghDir, "lookup-started"), filepath.Join(r.ghDir, "go-on")
			script := "#!/bin/sh\ncase \"$1 $2\" in \"pr list\")\n" +
				"  touch '" + started + "'\n" +
				"  i=0; while [ ! -f '" + goOn + "' ] && [ $i -lt 200 ]; do sleep 0.05; i=$((i+1)); done\n" +
				"  cat '" + filepath.Join(r.ghDir, "prs.json") + "' ;;\nesac\n"
			testsupport.WriteScript(t, filepath.Join(r.ghDir, "gh"), script)
			turnDone := make(chan error, 1)
			go func() {
				turnDone <- r.handler.handleStartConversation(context.Background(), startOf("j1", "cmsg_1"))
			}()

			deadline := time.Now().Add(10 * time.Second)
			for _, err := os.Stat(started); err != nil; _, err = os.Stat(started) {
				if time.Now().After(deadline) {
					t.Fatal("the PR lookup never started")
				}
				time.Sleep(20 * time.Millisecond)
			}
			storedDuringLookup := r.job("j1").BranchName
			if err := os.WriteFile(goOn, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := <-turnDone; err != nil {
				t.Fatalf("start: %v", err)
			}

			if storedDuringLookup == "main" || !r.remoteHas(storedDuringLookup, "c.txt") {
				t.Errorf("during the PR lookup the job stored %q, want the branch the work was pushed to", storedDuringLookup)
			}
			if stored := r.job("j1").BranchName; stored != storedDuringLookup {
				t.Errorf("after the turn the job stores %q, during the lookup %q", stored, storedDuringLookup)
			}
		})
	}
}
