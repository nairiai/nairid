package handlers

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nairid/core"
	"nairid/models"
	"nairid/services"
)

// jobFolderJobOf is a job of backend-bot, an agent with the repos acme/api and acme/web, laid out in a job folder.
func jobFolderJobOf(t *testing.T) models.JobData {
	t.Helper()
	jobFolder := filepath.Join(t.TempDir(), "j1")
	return models.JobData{
		JobID: "j1", BranchName: "nairid/fix-login", WorktreePath: jobFolder, ClaudeSessionID: "session-1",
		PullRequestID: "none", Status: models.JobStatusCompleted, Mode: models.AgentModeExecute,
		Repos: []models.JobRepo{
			{
				Repo: "acme/api", ClonePath: "/home/agentrunner/repos/acme/api",
				WorktreePath: filepath.Join(jobFolder, "acme", "api"), BranchName: "nairid/fix-login",
				PullRequests: []models.JobPullRequest{{Number: 41, URL: "https://github.com/acme/api/pull/41"}},
			},
			{
				Repo: "acme/web", ClonePath: "/home/agentrunner/repos/acme/web",
				WorktreePath: filepath.Join(jobFolder, "acme", "web"), BranchName: "nairid/fix-login",
			},
		},
	}
}

func TestEveryWriteOfAFollowUpKeepsTheRepos(t *testing.T) {
	f := newJobFolderFixture(t)
	f.start(t, "j1", "cmsg_0")
	seeded := *f.job(t, "j1")
	handler := f.handler
	// While a turn runs, each repo is saved as maybe holding work that is not on GitHub; the safety net after it
	// says otherwise.
	duringTurn := reposForTurn(seeded.Repos)
	assertKeptAs := func(when string, repos []models.JobRepo) {
		t.Helper()
		job, _ := handler.appState.GetJobData("j1")
		if !reflect.DeepEqual(job.Repos, repos) || job.BranchName != seeded.BranchName ||
			job.WorktreePath != seeded.WorktreePath {
			t.Errorf("%s the job has repos %+v, branch %q and folder %q, want %+v, %q and %q", when,
				job.Repos, job.BranchName, job.WorktreePath, repos, seeded.BranchName, seeded.WorktreePath)
		}
	}
	assertKept := func(when string) { t.Helper(); assertKeptAs(when, seeded.Repos) }
	f.agent.duringRun = func(string) { assertKeptAs("while a follow-up runs,", duringTurn) }

	if err := handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_1")); err != nil {
		t.Fatalf("follow-up: %v", err)
	}
	assertKept("after a follow-up,")

	f.agent.duringRun = func(string) {}
	failing := &failingFolderAgent{folderAgent: f.agent}
	handler.claudeService = failing
	if err := handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_2")); err == nil {
		t.Fatal("the follow-up was meant to fail")
	}
	assertKept("after a follow-up that failed,")
	handler.claudeService = f.agent

	stopped, stop := context.WithCancel(context.Background())
	stop()
	err := handler.handleUserMessage(stopped, followUpTo("j1", "cmsg_3"))
	if _, ok := core.IsTurnStopped(err); !ok {
		t.Fatalf("follow-up returned %v, want the turn stopped", err)
	}
	assertKept("after a follow-up that was stopped,")
}

type failingFolderAgent struct{ *folderAgent }

func (a *failingFolderAgent) ContinueConversationWithProgress(
	context.Context, string, string, string, string, string, time.Duration, string, services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	return nil, errors.New("the CLI crashed")
}

// A job stopped before it had a session starts over at its next message, in the job folder it has: an open
// job keeps its layout, and the folder keeps what the stopped turn left in it.
func TestAJobStoppedBeforeItsSessionKeepsItsJobFolder(t *testing.T) {
	t.Setenv("NAIRI_CONFIG_DIR", t.TempDir())
	statePath := filepath.Join(t.TempDir(), "state.json")
	handler := startHandlerLikeAFreshProcess(t, &effortRecordingAgent{}, statePath, quietBackend(t))
	job := jobFolderJobOf(t)
	job.ClaudeSessionID = ""

	if err := handler.keepJobWithoutSession(job); err != nil {
		t.Fatalf("keepJobWithoutSession: %v", err)
	}

	stored, _ := handler.appState.GetJobData("j1")
	if !reflect.DeepEqual(stored.Repos, job.Repos) || stored.BranchName != job.BranchName || stored.WorktreePath != job.WorktreePath {
		t.Errorf("the job is kept with repos %+v, branch %q and folder %q, want its job folder %q",
			stored.Repos, stored.BranchName, stored.WorktreePath, job.WorktreePath)
	}
	if stored.ClaudeSessionID != "" || stored.Status != models.JobStatusCompleted {
		t.Errorf("the job is kept with session %q and status %q, want none and completed", stored.ClaudeSessionID, stored.Status)
	}
}

// An agent with one repo, or none, saves its jobs as before: no write of a start or a follow-up has the key.
func TestAJobWithoutReposIsSavedAsBeforeOnEveryWrite(t *testing.T) {
	for _, setup := range everyJobMode {
		t.Run(setup.name, func(t *testing.T) {
			handler, _ := handlerInFolderSetup(t, setup, &effortRecordingAgent{})
			var writes atomic.Int32
			restore := models.SetAfterPersistForTest(func(path string) {
				writes.Add(1)
				if data, err := os.ReadFile(path); err != nil || strings.Contains(string(data), `"repos"`) {
					t.Errorf("a write of the state file has the key repos (read error %v)", err)
				}
			})
			defer restore()

			if err := handler.handleStartConversation(context.Background(), startOf("j1", "cmsg_1")); err != nil {
				t.Fatalf("start: %v", err)
			}
			if err := handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_2")); err != nil {
				t.Fatalf("follow-up: %v", err)
			}

			if writes.Load() == 0 {
				t.Error("the state file was never written")
			}
			if job, _ := handler.appState.GetJobData("j1"); job.Repos != nil {
				t.Errorf("the job has repos %+v, want none", job.Repos)
			}
		})
	}
}
