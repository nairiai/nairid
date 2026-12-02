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

	"nairid/core"
	"nairid/models"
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
	t.Setenv("NAIRI_CONFIG_DIR", t.TempDir())
	agent := &effortRecordingAgent{}
	handler := startHandlerLikeAFreshProcess(t, agent, filepath.Join(t.TempDir(), "state.json"), quietBackend(t))
	seeded := jobFolderJobOf(t)
	if err := handler.appState.UpdateJobData("j1", seeded); err != nil {
		t.Fatal(err)
	}
	assertKept := func(when string) {
		t.Helper()
		job, _ := handler.appState.GetJobData("j1")
		if !reflect.DeepEqual(job.Repos, seeded.Repos) || job.BranchName != seeded.BranchName ||
			job.WorktreePath != seeded.WorktreePath {
			t.Errorf("%s the job has repos %+v, branch %q and folder %q, want %+v, %q and %q", when,
				job.Repos, job.BranchName, job.WorktreePath, seeded.Repos, seeded.BranchName, seeded.WorktreePath)
		}
	}
	agent.duringTurn = func() { assertKept("while a follow-up runs,") }

	if err := handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_1")); err != nil {
		t.Fatalf("follow-up: %v", err)
	}
	assertKept("after a follow-up,")

	agent.nextTurnErr = errors.New("the CLI crashed")
	if err := handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_2")); err == nil {
		t.Fatal("the follow-up was meant to fail")
	}
	assertKept("after a follow-up that failed,")

	stopped, stop := context.WithCancel(context.Background())
	stop()
	err := handler.handleUserMessage(stopped, followUpTo("j1", "cmsg_3"))
	if _, ok := core.IsTurnStopped(err); !ok {
		t.Fatalf("follow-up returned %v, want the turn stopped", err)
	}
	assertKept("after a follow-up that was stopped,")
}

// A job stopped before it had a session starts over at its next message, which lays it out again.
func TestAJobStoppedBeforeItsSessionKeepsNoRepos(t *testing.T) {
	t.Setenv("NAIRI_CONFIG_DIR", t.TempDir())
	statePath := filepath.Join(t.TempDir(), "state.json")
	handler := startHandlerLikeAFreshProcess(t, &effortRecordingAgent{}, statePath, quietBackend(t))
	job := jobFolderJobOf(t)
	job.ClaudeSessionID = ""

	if err := handler.keepJobWithoutSession(job); err != nil {
		t.Fatalf("keepJobWithoutSession: %v", err)
	}

	stored, _ := handler.appState.GetJobData("j1")
	if stored.Repos != nil || stored.BranchName != "" || stored.WorktreePath != "" {
		t.Errorf("the job is kept with repos %+v, branch %q and folder %q, want none of them",
			stored.Repos, stored.BranchName, stored.WorktreePath)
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
