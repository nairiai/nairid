package handlers

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gammazero/workerpool"

	"nairid/clients"
	"nairid/core"
	"nairid/internal/testsupport"
	"nairid/models"
	"nairid/services"
	"nairid/usecases"
)

// folderAgent records where each turn ran and what it was told, and can leave work in a repo folder.
type folderAgent struct {
	services.CLIAgent
	mu        sync.Mutex
	kinds     []string
	workDirs  []string
	prompts   []string
	outbound  []string // the job's outbound folder each turn was given
	session   string
	writeTo   string // a repo folder in the job folder, as acme/web
	duringRun func(workDir string)
	runErr    error                                     // what the run ends with, after duringRun
	toolRun   func(ctx context.Context, workDir string) // gets the context the tool's command is built with
}

func (a *folderAgent) turn(ctx context.Context, kind, prompt, workDir, outboundDir string) (*services.CLIAgentResult, error) {
	a.mu.Lock()
	a.kinds = append(a.kinds, kind)
	a.workDirs = append(a.workDirs, workDir)
	a.prompts = append(a.prompts, prompt)
	a.outbound = append(a.outbound, outboundDir)
	session, writeTo, duringRun, toolRun, runErr := a.session, a.writeTo, a.duringRun, a.toolRun, a.runErr
	a.mu.Unlock()
	if toolRun != nil {
		toolRun(ctx, workDir)
	}
	if writeTo != "" {
		if err := os.WriteFile(filepath.Join(workDir, writeTo, "change.txt"), []byte("work"), 0o644); err != nil {
			return nil, err
		}
	}
	if duringRun != nil {
		duringRun(workDir)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if runErr != nil {
		return nil, runErr
	}
	return &services.CLIAgentResult{Output: "done", SessionID: session}, nil
}

func (a *folderAgent) StartNewConversationWithProgress(
	ctx context.Context, prompt, _, workDir, _ string, _ time.Duration, outboundDir string, _ services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	return a.turn(ctx, "start", prompt, workDir, outboundDir)
}

func (a *folderAgent) ContinueConversationWithProgress(
	ctx context.Context, _, prompt, _, workDir, _ string, _ time.Duration, outboundDir string, _ services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	return a.turn(ctx, "continue", prompt, workDir, outboundDir)
}

func (a *folderAgent) Model() string     { return "" }
func (a *folderAgent) AgentName() string { return "codex" }

func (a *folderAgent) lastWorkDir() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.workDirs[len(a.workDirs)-1]
}

// jobFolderFixture is backend-bot, an agent with the repos acme/api (its home) and acme/web, each a clone of
// its own bare remote, with HOME in a temp folder.
type jobFolderFixture struct {
	git         func(dir string, args ...string) string
	home        string
	ghDir       string
	api, web    string
	names       []string          // the agent's repos, its home first
	clones      map[string]string // the clone of each repo, by name
	handler     *MessageHandler
	outbox      *outbox
	agent       *folderAgent
	jobFolders  *usecases.AgentJobFolders
	clonesState usecases.ClonesState
}

func newJobFolderFixture(t *testing.T) *jobFolderFixture {
	t.Helper()
	return newJobFolderFixtureOf(t, "acme/api", "acme/web")
}

// newJobFolderFixtureOf is backend-bot with the repos names, the first its home.
func newJobFolderFixtureOf(t *testing.T, names ...string) *jobFolderFixture {
	t.Helper()
	git := gitWithoutUserConfig(t)
	t.Setenv("AGENT_EXEC_USER", "")
	t.Setenv("MAX_CONCURRENCY", "1")
	home := t.TempDir()
	t.Setenv("HOME", home)
	clone := func() string {
		remote, repo := t.TempDir(), t.TempDir()
		testsupport.RepoOnBareRemote(t, remote, repo)
		return repo
	}
	f := &jobFolderFixture{git: git, home: home, names: names, clones: map[string]string{}, agent: &folderAgent{session: "session-1"}}
	for _, name := range names {
		f.clones[name] = clone()
	}
	f.api, f.web = f.clones["acme/api"], f.clones["acme/web"]
	f.fakeGitHubCLI(t)
	f.clonesState = usecases.ClonesReady
	f.newHandler(t)
	return f
}

// newHandler gives the fixture a new handler, with nothing in its state yet, as nairid has when it starts.
func (f *jobFolderFixture) newHandler(t *testing.T) {
	t.Helper()
	home := f.clones[f.names[0]]
	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return home })
	f.handler, f.outbox = handlerWithOutbox(t, f.agent, gitClient)
	f.handler.appState.SetRepositoryContext(&models.RepositoryContext{IsRepoMode: true, RepoPath: home})
	f.handler.gitUseCase.SetNamespace("backend-bot")
	f.jobFolders = f.handler.gitUseCase.NewAgentJobFolders(f.agentRepos(t, f.names...),
		func() usecases.ClonesState { return f.clonesState })
	f.handler.SetJobFolders(f.jobFolders)
}

// fakeGitHubCLI puts a gh first on PATH that writes down each call with the name of the folder it ran in, as
// "web pr list ...", and answers a PR lookup in a folder named web from prs-web.json, or with no PR.
func (f *jobFolderFixture) fakeGitHubCLI(t *testing.T) {
	t.Helper()
	f.ghDir = t.TempDir()
	script := "#!/bin/sh\nrepo=$(basename \"$(pwd)\")\necho \"$repo $*\" >> '" + filepath.Join(f.ghDir, "calls") + "'\n" +
		"case \"$1 $2\" in \"pr list\") cat '" + f.ghDir + "'/prs-\"$repo\".json 2>/dev/null || echo '[]' ;; *) exit 1 ;; esac\n"
	testsupport.WriteScript(t, filepath.Join(f.ghDir, "gh"), script)
	t.Setenv("PATH", f.ghDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// openPRs is what gh answers to a PR lookup in the folder named repo, as web.
func (f *jobFolderFixture) openPRs(t *testing.T, repo, answer string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.ghDir, "prs-"+repo+".json"), []byte(answer), 0o600); err != nil {
		t.Fatal(err)
	}
}

// remoteOf is the bare remote a clone of the fixture pushes to.
func (f *jobFolderFixture) remoteOf(t *testing.T, clone string) string {
	t.Helper()
	return f.git(clone, "remote", "get-url", "origin")
}

// ghCalls are the calls of gh so far, one per line.
func (f *jobFolderFixture) ghCalls() []string {
	calls, _ := os.ReadFile(filepath.Join(f.ghDir, "calls"))
	if len(calls) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(calls), "\n"), "\n")
}

func (f *jobFolderFixture) agentRepos(t *testing.T, names ...string) []usecases.AgentRepo {
	t.Helper()
	clones := f.clones
	var repos []usecases.AgentRepo
	for _, name := range names {
		parsed, err := usecases.ParseRepoName("github.com/" + name)
		if err != nil {
			t.Fatal(err)
		}
		repos = append(repos, usecases.AgentRepo{Name: parsed, ClonePath: clones[name]})
	}
	return repos
}

func (f *jobFolderFixture) folderOf(jobID string) string {
	return filepath.Join(f.home, ".nairi_jobs", "backend-bot", jobID)
}

func (f *jobFolderFixture) job(t *testing.T, jobID string) *models.JobData {
	t.Helper()
	job, exists := f.handler.appState.GetJobData(jobID)
	if !exists {
		t.Fatalf("job %s is not saved", jobID)
	}
	return job
}

func (f *jobFolderFixture) start(t *testing.T, jobID, processedMessageID string) {
	t.Helper()
	if err := f.handler.handleStartConversation(context.Background(), startOf(jobID, processedMessageID)); err != nil {
		t.Fatalf("start %s: %v", jobID, err)
	}
}

func (f *jobFolderFixture) reply(t *testing.T, jobID, processedMessageID string) {
	t.Helper()
	if err := f.handler.handleUserMessage(context.Background(), followUpTo(jobID, processedMessageID)); err != nil {
		t.Fatalf("reply in %s: %v", jobID, err)
	}
}

// sent waits until the queue has handed over what was sent, then gives the texts of the system messages and the
// reasons of the job complete messages.
func (f *jobFolderFixture) sent(t *testing.T) (texts, reasons []string) {
	t.Helper()
	f.outbox.flush()
	for _, msg := range f.outbox.ofType(models.MessageTypeSystemMessage) {
		texts = append(texts, msg.Payload.(models.SystemMessagePayload).Message)
	}
	for _, msg := range f.outbox.ofType(models.MessageTypeJobComplete) {
		reasons = append(reasons, msg.Payload.(models.JobCompletePayload).Reason)
	}
	return texts, reasons
}

func branchOf(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "symbolic-ref", "--short", "HEAD").Output()
	if err != nil {
		t.Fatalf("branch of %s: %v", dir, err)
	}
	return strings.TrimSpace(string(out))
}

func TestANewJobOfAnAgentWithTwoReposWorksInItsJobFolder(t *testing.T) {
	f := newJobFolderFixture(t)

	f.start(t, "j1", "cmsg_1")
	f.reply(t, "j1", "cmsg_2")

	folder := f.folderOf("j1")
	job := f.job(t, "j1")
	if job.WorktreePath != folder || len(job.Repos) != 2 || job.Repos[0].Repo != "acme/api" || job.Repos[1].Repo != "acme/web" {
		t.Fatalf("job saved with folder %q and repos %+v, want %s with acme/api and acme/web", job.WorktreePath, job.Repos, folder)
	}
	for _, repo := range job.Repos {
		if repo.WorktreePath != filepath.Join(folder, repo.Repo) || branchOf(t, repo.WorktreePath) != job.BranchName {
			t.Errorf("repo %s is at %s, want %s on the job's branch %s", repo.Repo, repo.WorktreePath,
				filepath.Join(folder, repo.Repo), job.BranchName)
		}
	}
	for i, workDir := range f.agent.workDirs {
		if workDir != folder {
			t.Errorf("turn %d ran in %q, want the job folder %s", i+1, workDir, folder)
		}
	}
	want := "each in its own folder: acme/api and acme/web. Work inside these folders"
	for i, prompt := range f.agent.prompts {
		if !strings.Contains(prompt, want) {
			t.Errorf("turn %d was not told to work inside the repo folders:\n%s", i+1, prompt)
		}
	}
	for _, name := range usecases.JobFolderFiles {
		if _, err := os.Stat(filepath.Join(folder, name)); err != nil {
			t.Errorf("the job folder has no %s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(f.home, ".nairi_worktrees")); err == nil {
		t.Error("a one-repo worktree was made for the job")
	}
}

// The safety net saves the work of each repo the turn changed on the job's branch, pushes it and says so once; a
// repo the turn did not change gets no push, no PR lookup and no line.
func TestATurnInAJobFolderSavesTheWorkOfTheRepoItChanged(t *testing.T) {
	f := newJobFolderFixture(t)
	f.agent.writeTo = "acme/web"

	f.start(t, "j1", "cmsg_1")
	f.agent.writeTo = ""
	f.reply(t, "j1", "cmsg_2")

	job := f.job(t, "j1")
	web := filepath.Join(f.folderOf("j1"), "acme", "web")
	if status := f.git(web, "status", "--porcelain"); status != "" {
		t.Errorf("the repo folder has status %q, want its work committed", status)
	}
	f.git(f.remoteOf(t, f.web), "cat-file", "-e", "refs/heads/"+job.BranchName+":change.txt")
	if branch := remoteBranch(f.remoteOf(t, f.api), job.BranchName); branch != "" {
		t.Errorf("acme/api got the job's branch at %.7s, want no push from a repo the turn did not change", branch)
	}
	if job.UnsavedWork {
		t.Error("the job is saved as having unsaved work")
	}
	want := []string{"Work saved on branch " + job.BranchName + " in acme/web. No PR is open."}
	if texts, reasons := f.sent(t); strings.Join(texts, "|") != strings.Join(want, "|") || len(reasons) != 0 {
		t.Errorf("the thread got %q and the job ended with %q, want only %q", texts, reasons, want)
	}
	afterTurn := "web pr list --head=" + job.BranchName + " --state=open"
	beforeTurn := "web pr list --head=" + job.BranchName + " --state=all"
	if calls := f.ghCalls(); len(calls) != 3 || !strings.HasPrefix(calls[0], afterTurn) ||
		!strings.HasPrefix(calls[1], beforeTurn) || calls[2] != calls[0] {
		t.Errorf("gh was called %q, want one PR lookup in acme/web after each turn, and its PRs before the follow-up", calls)
	}
}

func TestATurnStoppedBeforeItsSessionStartsOverInTheSameJobFolder(t *testing.T) {
	f := newJobFolderFixture(t)
	f.agent.writeTo = "acme/api"
	f.agent.session = ""
	stopped, stop := context.WithCancel(context.Background())
	stop()

	err := f.handler.handleStartConversation(stopped, startOf("j1", "cmsg_1"))
	if _, ok := core.IsTurnStopped(err); !ok {
		t.Fatalf("start returned %v, want the turn stopped", err)
	}
	folder := f.job(t, "j1").WorktreePath
	f.agent.writeTo, f.agent.session = "", "session-1"
	f.reply(t, "j1", "cmsg_2")

	if f.agent.lastWorkDir() != folder || folder != f.folderOf("j1") {
		t.Errorf("the job started over in %q, want its job folder %s", f.agent.lastWorkDir(), folder)
	}
	if _, err := os.Stat(filepath.Join(folder, "acme", "api", "change.txt")); err != nil {
		t.Errorf("the stopped turn's work is gone: %v", err)
	}
	if job := f.job(t, "j1"); job.ClaudeSessionID != "session-1" || len(job.Repos) != 2 {
		t.Errorf("the job has session %q and repos %+v after it started over", job.ClaudeSessionID, job.Repos)
	}
}

func TestAJobFolderJobEndsWithOneMessageWhenTheAgentLacksOneOfItsRepos(t *testing.T) {
	for name, agentNow := range map[string]func(f *jobFolderFixture, t *testing.T) JobFolderMaker{
		// The limit set back to 1, or the repo list call failing three times: nairid starts with its one repo.
		"an agent with one repo": func(*jobFolderFixture, *testing.T) JobFolderMaker { return nil },
		"an agent without acme/web": func(f *jobFolderFixture, t *testing.T) JobFolderMaker {
			return f.handler.gitUseCase.NewAgentJobFolders(f.agentRepos(t, "acme/api"),
				func() usecases.ClonesState { return usecases.ClonesReady })
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newJobFolderFixture(t)
			f.agent.writeTo = "acme/web"
			f.start(t, "j1", "cmsg_1")
			f.handler.jobFolders = agentNow(f, t)
			turns := len(f.agent.workDirs)
			toldBefore, _ := f.sent(t)

			f.handler.HandleMessage(followUpTo("j1", "cmsg_2"))

			texts, reasons := f.sent(t)
			texts = texts[len(toldBefore):]
			if len(reasons) != 1 || reasons[0] != jobFolderJobEndsText || len(texts) != 0 {
				t.Errorf("the job ended with %q and the thread got %q, want one message %q", reasons, texts, jobFolderJobEndsText)
			}
			if _, exists := f.handler.appState.GetJobData("j1"); exists {
				t.Error("the job is still saved")
			}
			if len(f.agent.workDirs) != turns {
				t.Error("a turn ran")
			}
			if _, err := os.Stat(filepath.Join(f.folderOf("j1"), "acme", "web", "change.txt")); err != nil {
				t.Errorf("the job's work is gone: %v", err)
			}
		})
	}
}

type fakeJobFolders struct{ err error }

func (m fakeJobFolders) WaitForRemoval() {}

func (m fakeJobFolders) MakeJobFolder(string) (string, []models.JobRepo, func(), error) {
	return "", nil, nil, m.err
}
func (fakeJobFolders) HasRepos([]models.JobRepo) bool { return true }
func (m fakeJobFolders) StartFreshBranch(models.JobRepo, clients.BranchPullRequest) (string, error) {
	return "", m.err
}

func TestAStartThatCannotGetItsJobFolderYetWaitsThenGivesUp(t *testing.T) {
	for _, tc := range []struct {
		why             string
		err             error
		waits, gaveUpAs string
	}{
		{"the disk is almost full", usecases.ErrDiskAlmostFull, diskFullWaitsText, diskFullGaveUpNotice()},
		{"the clones are being made", usecases.ErrReposBeingCloned, reposBeingClonedText, reposNotReadyText},
		{"a folder from a start that did not finish holds work", usecases.ErrJobFolderKept, reposBeingClonedText, reposNotReadyText},
		{"git fails", errors.New("repo acme/web: git fetch failed in /home/agentrunner/repos/acme/web"), reposBeingClonedText, reposNotReadyText},
	} {
		t.Run(tc.why, func(t *testing.T) {
			f := newJobFolderFixture(t)
			f.handler.SetJobFolders(fakeJobFolders{tc.err})
			start := startOf("j1", "cmsg_1")

			f.handler.HandleMessage(start)
			f.handler.HandleMessage(start)
			texts, _ := f.sent(t)
			if len(texts) != 1 || texts[0] != tc.waits {
				t.Errorf("while it waits the thread got %q, want %q once", texts, tc.waits)
			}
			if f.handler.appState.IsMessageDone("cmsg_1") || len(f.outbox.ofType(models.MessageTypeProcessingMessage)) != 0 {
				t.Error("the waiting message was answered or shown as being worked on")
			}

			anHourAgo(t, f.handler.appState, "cmsg_1")
			f.handler.HandleMessage(start)

			texts, reasons := f.sent(t)
			if len(texts) != 2 || texts[1] != tc.gaveUpAs || len(reasons) != 0 {
				t.Errorf("after the hour the thread got %q and the job ended with %q, want %q then %q", texts, reasons, tc.waits, tc.gaveUpAs)
			}
			if !f.handler.appState.IsMessageDone("cmsg_1") {
				t.Error("the message was not answered after the hour")
			}
			if len(f.agent.workDirs) != 0 {
				t.Error("a turn ran")
			}
			for _, text := range texts {
				if strings.HasPrefix(text, "nairid encountered error") {
					t.Errorf("the text %q would close the job", text)
				}
			}
		})
	}
}

// anHourAgo moves the start of a saved wait back by the time a start waits at most.
func anHourAgo(t *testing.T, appState *models.AppState, processedMessageID string) {
	t.Helper()
	if err := appState.ForgetWaitingStart(processedMessageID); err != nil {
		t.Fatal(err)
	}
	if _, err := appState.TellWaitingStart(processedMessageID, time.Now().Add(-jobStartHoldLimit), time.Time{}); err != nil {
		t.Fatal(err)
	}
}

// A start never runs in a half-made folder: while the clones are being made no folder is made, and a clone that
// cannot be used is said at once.
func TestAStartMakesNoFolderUntilEveryCloneIsThere(t *testing.T) {
	f := newJobFolderFixture(t)
	f.clonesState = usecases.ClonesBeingMade

	f.handler.HandleMessage(startOf("j1", "cmsg_1"))
	if _, err := os.Lstat(f.folderOf("j1")); err == nil {
		t.Error("a job folder was made while the clones were being made")
	}

	f.clonesState = usecases.ClonesNotMade
	f.handler.HandleMessage(startOf("j2", "cmsg_2"))
	texts, _ := f.sent(t)
	if len(texts) != 2 || texts[0] != reposBeingClonedText || texts[1] != reposNotReadyText {
		t.Errorf("the threads got %q, want %q and %q", texts, reposBeingClonedText, reposNotReadyText)
	}

	f.clonesState = usecases.ClonesReady
	f.handler.HandleMessage(startOf("j1", "cmsg_1"))
	if f.job(t, "j1").WorktreePath != f.folderOf("j1") {
		t.Error("the start did not run in its job folder once the clones were there")
	}
}

// nairid stopped after it made a job's folder and before it saved the job: the message comes again and the
// job gets a new folder. A folder with work in it that is not on GitHub stays, and the job waits.
func TestAStartAfterARestartWhileItsFolderWasMadeMakesItAgain(t *testing.T) {
	f := newJobFolderFixture(t)
	_, repos, done, err := f.jobFolders.MakeJobFolder("j1")
	if err != nil {
		t.Fatal(err)
	}
	done()

	f.start(t, "j1", "cmsg_1")
	if job := f.job(t, "j1"); job.BranchName == repos[0].BranchName || branchOf(t, job.Repos[1].WorktreePath) != job.BranchName {
		t.Errorf("the job runs on %q, want a new folder on a new branch, not the half-made one on %q", job.BranchName, repos[0].BranchName)
	}

	_, repos, done, err = f.jobFolders.MakeJobFolder("j2")
	if err != nil {
		t.Fatal(err)
	}
	done()
	work := filepath.Join(repos[1].WorktreePath, "kept.txt")
	if err := os.WriteFile(work, []byte("work"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.handler.handleStartConversation(context.Background(), startOf("j2", "cmsg_2")); !errors.Is(err, errJobStartWaits) {
		t.Errorf("the start over a folder with work that is not on GitHub gave %v, want it to wait", err)
	}
	if _, err := os.Stat(work); err != nil {
		t.Errorf("the work in the old folder is gone: %v", err)
	}
}

func TestTwoJobsAtOnceInTheSameReposGetAFolderEach(t *testing.T) {
	f := newJobFolderFixture(t)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, jobID := range []string{"j1", "j2"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, done, err := f.jobFolders.MakeJobFolder(jobID)
			if err == nil {
				done()
			}
			errs[i] = err
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatalf("making two job folders at once: %v", err)
	}
	for _, jobID := range []string{"j1", "j2"} {
		for _, repo := range []string{"acme/api", "acme/web"} {
			if _, err := os.Stat(filepath.Join(f.folderOf(jobID), repo, ".git")); err != nil {
				t.Errorf("job %s has no folder of %s: %v", jobID, repo, err)
			}
		}
	}
	if branchOf(t, filepath.Join(f.folderOf("j1"), "acme", "api")) == branchOf(t, filepath.Join(f.folderOf("j2"), "acme", "api")) {
		t.Error("the two jobs are on one branch")
	}
}

func TestAJobFolderStaysWhenItsJobIsGivenAwayEndsOrIsTooOld(t *testing.T) {
	for name, end := range map[string]func(f *jobFolderFixture, t *testing.T){
		"given to another agent": func(f *jobFolderFixture, _ *testing.T) { f.handler.forgetJob("j1") },
		"idle for 25 hours": func(f *jobFolderFixture, t *testing.T) {
			job := f.job(t, "j1")
			job.UpdatedAt = time.Now().Add(-26 * time.Hour)
			if err := f.handler.appState.UpdateJobData("j1", *job); err != nil {
				t.Fatal(err)
			}
			if err := f.handler.checkJobIdleness("j1", *f.job(t, "j1")); err != nil {
				t.Fatal(err)
			}
		},
		"too old to recover": func(f *jobFolderFixture, t *testing.T) {
			job := f.job(t, "j1")
			job.Status, job.UpdatedAt = models.JobStatusInProgress, time.Now().Add(-25*time.Hour)
			if err := f.handler.appState.UpdateJobData("j1", *job); err != nil {
				t.Fatal(err)
			}
			RecoverJobs(f.handler.appState, f.handler.gitUseCase, NewJobDispatcher(f.handler, workerpool.New(1), f.handler.appState), f.handler)
			// The "could not resume" notice is queued from its own goroutine; it must land before the sender closes.
			for deadline := time.Now().Add(5 * time.Second); len(f.outbox.ofType(models.MessageTypeSystemMessage)) == 0; {
				if time.Now().After(deadline) {
					t.Fatal("the stale job's thread was not told")
				}
				time.Sleep(20 * time.Millisecond)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newJobFolderFixture(t)
			f.agent.writeTo = "acme/web"
			f.start(t, "j1", "cmsg_1")

			end(f, t)

			if _, exists := f.handler.appState.GetJobData("j1"); exists {
				t.Fatal("the job is still saved")
			}
			for _, repo := range []string{"acme/api", "acme/web"} {
				if _, err := os.Stat(filepath.Join(f.folderOf("j1"), repo, ".git")); err != nil {
					t.Errorf("the folder of %s is gone: %v", repo, err)
				}
			}
			if _, err := os.Stat(filepath.Join(f.folderOf("j1"), "acme", "web", "change.txt")); err != nil {
				t.Errorf("the job's work is gone: %v", err)
			}
		})
	}
}

// The idle check asks GitHub nothing for a job folder job: its PRs are in several repos.
func TestTheIdleCheckOfAJobFolderJobLooksUpNoPR(t *testing.T) {
	f := newJobFolderFixture(t)
	f.start(t, "j1", "cmsg_1")

	if err := f.handler.checkJobIdleness("j1", *f.job(t, "j1")); err != nil {
		t.Fatal(err)
	}

	if job := f.job(t, "j1"); job.PullRequestID != "" {
		t.Errorf("the job's PR is %q after the idle check, want it not looked up", job.PullRequestID)
	}
}

func TestRecoveryRunsTheTurnOfAJobFolderJobInItsFolder(t *testing.T) {
	f := newJobFolderFixture(t)
	f.start(t, "j1", "cmsg_1")
	job := f.job(t, "j1")
	job.Status, job.LastMessage, job.ProcessedMessageID = models.JobStatusInProgress, "go on", "cmsg_2"
	if err := f.handler.appState.UpdateJobData("j1", *job); err != nil {
		t.Fatal(err)
	}
	f.recover(t)

	if status := f.job(t, "j1").Status; status != models.JobStatusCompleted {
		t.Errorf("the recovered job is %s, want it completed", status)
	}
	if len(f.agent.workDirs) != 2 || f.agent.lastWorkDir() != f.folderOf("j1") {
		t.Errorf("the turns ran in %q, want the recovered turn in the job folder %s", f.agent.workDirs, f.folderOf("j1"))
	}
	if texts, reasons := f.sent(t); len(texts) != 0 || len(reasons) != 0 {
		t.Errorf("the thread got %q and the job ended with %q, want neither", texts, reasons)
	}
}

// A second start of a job with a session in its job folder continues the session there.
func TestASecondStartOfAJobFolderJobContinuesItsSession(t *testing.T) {
	f := newJobFolderFixture(t)
	f.start(t, "j1", "cmsg_1")
	f.start(t, "j1", "cmsg_2")

	if strings.Join(f.agent.kinds, ",") != "start,continue" || f.agent.lastWorkDir() != f.folderOf("j1") {
		t.Errorf("the turns were %v, the last in %q, want a start then a reply in %s", f.agent.kinds, f.agent.lastWorkDir(), f.folderOf("j1"))
	}
}

type queuedStartEvictor struct {
	JobEvictor
	queued []models.BaseMessage
}

func (e *queuedStartEvictor) DropQueuedMessages(string) []models.BaseMessage { return e.queued }
func (e *queuedStartEvictor) EvictJob(string)                                {}

// A Stop that drops a waiting start of a job that has its job folder keeps the folder the job's.
func TestAStopThatDropsAWaitingStartKeepsTheJobFolder(t *testing.T) {
	f := newJobFolderFixture(t)
	f.agent.session = ""
	stopped, stop := context.WithCancel(context.Background())
	stop()
	_ = f.handler.handleStartConversation(stopped, startOf("j1", "cmsg_1"))
	kept := *f.job(t, "j1")
	f.handler.SetJobEvictor(&queuedStartEvictor{queued: []models.BaseMessage{startOf("j1", "cmsg_2")}})

	f.handler.dropQueuedMessages("j1")

	if job := f.job(t, "j1"); job.WorktreePath != kept.WorktreePath || len(job.Repos) != 2 || job.BranchName != kept.BranchName {
		t.Errorf("after the Stop the job has folder %q, branch %q and repos %+v, want its job folder %s",
			job.WorktreePath, job.BranchName, job.Repos, kept.WorktreePath)
	}
}
