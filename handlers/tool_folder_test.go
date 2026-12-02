package handlers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"nairid/clients"
	"nairid/core"
	"nairid/models"
	"nairid/services"
)

// folderRecordingAgent changes a file on every turn, and records the folder nairid starts it in and
// the folder nairid asks its session from for the commit message and the PR texts.
type folderRecordingAgent struct {
	services.CLIAgent
	name        string
	repo        string
	mu          sync.Mutex
	edits       int
	turnFolders []string
	textFolders []string
}

func (a *folderRecordingAgent) turn(workDir string) (*services.CLIAgentResult, error) {
	a.mu.Lock()
	a.turnFolders = append(a.turnFolders, workDir)
	a.edits++
	edit := a.edits
	a.mu.Unlock()
	if folder := cmp.Or(workDir, a.repo); folder != "" {
		if err := os.WriteFile(filepath.Join(folder, fmt.Sprintf("change-%d.txt", edit)), []byte("change"), 0o600); err != nil {
			return nil, err
		}
	}
	return &services.CLIAgentResult{Output: "done", SessionID: "session-1"}, nil
}

func (a *folderRecordingAgent) StartNewConversationWithProgress(
	_ context.Context, _, _, workDir, _ string, _ time.Duration, _ services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	return a.turn(workDir)
}

func (a *folderRecordingAgent) ContinueConversationWithProgress(
	_ context.Context, _, _, _, workDir, _ string, _ time.Duration, _ services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	return a.turn(workDir)
}

func (a *folderRecordingAgent) ContinueConversationInDir(_, _, workDir string) (*services.CLIAgentResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.textFolders = append(a.textFolders, workDir)
	return &services.CLIAgentResult{Output: "Fix the login test"}, nil
}

func (a *folderRecordingAgent) Model() string     { return "" }
func (a *folderRecordingAgent) AgentName() string { return a.name }

var everyTool = []string{"claude", "opencode", "codex", "cursor"}

type folderTestSetup struct {
	name           string
	maxConcurrency string
	noRepository   bool
}

var everyJobMode = []folderTestSetup{
	{name: "one job at a time", maxConcurrency: "1"},
	{name: "several jobs at a time", maxConcurrency: "2"},
	{name: "no repository", maxConcurrency: "1", noRepository: true},
}

// handlerInFolderSetup gives a handler whose repository is not the folder the test runs in, the way
// a self-hosted agent started with --repo from another folder has it.
func handlerInFolderSetup(t *testing.T, setup folderTestSetup, agent services.CLIAgent) (handler *MessageHandler, repo string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AGENT_EXEC_USER", "")
	t.Setenv("MAX_CONCURRENCY", setup.maxConcurrency)
	if setup.noRepository {
		handler, _ := handlerWithOutbox(t, agent, nil)
		return handler, ""
	}
	git := gitWithoutUserConfig(t)
	remote := t.TempDir()
	repo = t.TempDir()
	git(remote, "init", "-q", "--bare", "-b", "main")
	git(repo, "init", "-q", "-b", "main")
	git(repo, "commit", "-q", "--allow-empty", "-m", "base")
	git(repo, "remote", "add", "origin", remote)
	git(repo, "push", "-q", "-u", "origin", "main")
	fakeGitHub(t, openedPRURL)
	if cwd, err := os.Getwd(); err != nil || cwd == repo {
		t.Fatalf("the test must run outside the repository (cwd %q, err %v)", cwd, err)
	}
	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return repo })
	handler, _ = handlerWithOutbox(t, agent, gitClient)
	handler.appState.SetRepositoryContext(&models.RepositoryContext{IsRepoMode: true, RepoPath: repo})
	return handler, repo
}

// The job's folder: its worktree, with one job at a time the repository, and with no repository none.
func jobFolderOf(t *testing.T, handler *MessageHandler, agent *folderRecordingAgent, jobID string) string {
	t.Helper()
	job, _ := handler.appState.GetJobData(jobID)
	return cmp.Or(job.WorktreePath, agent.repo)
}

func assertFolders(t *testing.T, what string, got []string, want string) {
	t.Helper()
	if len(got) == 0 || slices.ContainsFunc(got, func(folder string) bool { return folder != want }) {
		t.Errorf("%s ran in %q, want %q every time", what, got, want)
	}
}

func TestEveryToolStartsANewJobInTheJobsFolder(t *testing.T) {
	for _, setup := range everyJobMode {
		for _, tool := range everyTool {
			t.Run(setup.name+", "+tool, func(t *testing.T) {
				agent := &folderRecordingAgent{name: tool}
				handler, repo := handlerInFolderSetup(t, setup, agent)
				agent.repo = repo

				if err := handler.handleStartConversation(context.Background(), startOf("j1", "cmsg_1")); err != nil {
					t.Fatalf("start: %v", err)
				}
				if err := handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_2")); err != nil {
					t.Fatalf("follow-up: %v", err)
				}

				want := jobFolderOf(t, handler, agent, "j1")
				if setup.noRepository && want != "" {
					t.Fatalf("an agent with no repository got the folder %q", want)
				}
				if job, _ := handler.appState.GetJobData("j1"); job.SessionInJobFolder != (want != "") {
					t.Errorf("the job saved session_in_job_folder %v, want %v", job.SessionInJobFolder, want != "")
				}
				assertFolders(t, "the tool", agent.turnFolders, want)
				if setup.noRepository {
					if len(agent.textFolders) != 0 {
						t.Errorf("nairid asked the session for texts in %q with no repository", agent.textFolders)
					}
					return
				}
				assertFolders(t, "nairid's question for the commit message and PR texts", agent.textFolders, want)
			})
		}
	}
}

// A job an older version began has no session_in_job_folder. Its Claude Code or OpenCode session is kept
// where that version started the tool, so the job stays there. Codex and Cursor move to the job's folder.
func TestAJobFromTheOlderVersionKeepsTheFolderItsSessionBeganIn(t *testing.T) {
	for _, setup := range everyJobMode[:2] {
		for _, tool := range everyTool {
			t.Run(setup.name+", "+tool, func(t *testing.T) {
				agent := &folderRecordingAgent{name: tool}
				handler, repo := handlerInFolderSetup(t, setup, agent)
				agent.repo = repo
				if err := handler.handleStartConversation(context.Background(), startOf("j1", "cmsg_1")); err != nil {
					t.Fatalf("start: %v", err)
				}
				job, _ := handler.appState.GetJobData("j1")
				job.SessionInJobFolder = false
				if err := handler.appState.UpdateJobData("j1", *job); err != nil {
					t.Fatal(err)
				}
				agent.turnFolders, agent.textFolders = nil, nil

				if err := handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_2")); err != nil {
					t.Fatalf("follow-up: %v", err)
				}

				want := jobFolderOf(t, handler, agent, "j1")
				if (tool == "claude" || tool == "opencode") && job.WorktreePath == "" {
					want = ""
				}
				assertFolders(t, "the tool", agent.turnFolders, want)
				assertFolders(t, "nairid's question for the commit message and PR texts", agent.textFolders, want)
				if job, _ := handler.appState.GetJobData("j1"); job.SessionInJobFolder {
					t.Error("the job became one whose session began in the job's folder, want it left as the older version saved it")
				}
			})
		}
	}
}

func TestEveryWriteOfAFollowUpKeepsWhereAndHowItsSessionBegan(t *testing.T) {
	t.Setenv("NAIRI_CONFIG_DIR", t.TempDir())
	agent := &effortRecordingAgent{}
	handler := startHandlerLikeAFreshProcess(t, agent, filepath.Join(t.TempDir(), "state.json"), quietBackend(t))
	if err := handler.appState.UpdateJobData("j1", models.JobData{
		JobID: "j1", ClaudeSessionID: "session-1", Status: models.JobStatusCompleted, Mode: models.AgentModeExecute,
		SessionInJobFolder: true, SessionHasRules: true,
	}); err != nil {
		t.Fatal(err)
	}
	assertKept := func(when string) {
		t.Helper()
		job, _ := handler.appState.GetJobData("j1")
		if !job.SessionInJobFolder {
			t.Errorf("%s the job lost session_in_job_folder", when)
		}
		if !job.SessionHasRules {
			t.Errorf("%s the job lost session_has_rules", when)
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
	if _, ok := core.IsTurnStopped(handler.handleUserMessage(stopped, followUpTo("j1", "cmsg_3"))); !ok {
		t.Fatal("the follow-up was meant to be stopped")
	}
	assertKept("after a follow-up that was stopped,")
}

func TestEveryWriteOfAStartThatLeavesASessionSavesItsFolder(t *testing.T) {
	for _, tc := range []struct {
		turn    string
		turnErr error
		stopped bool
	}{
		{turn: "finishes"},
		{turn: "times out", turnErr: &core.ErrSessionTimeout{Timeout: time.Hour, SessionID: "session-1", Err: errors.New("signal: killed")}},
		{turn: "is stopped", stopped: true},
	} {
		t.Run("the turn "+tc.turn, func(t *testing.T) {
			handler, repo := handlerInFolderSetup(t, everyJobMode[0], &effortRecordingAgent{nextTurnErr: tc.turnErr})
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			if tc.stopped {
				stop()
			}

			_ = handler.handleStartConversation(ctx, startOf("j1", "cmsg_1"))

			job, _ := handler.appState.GetJobData("j1")
			if job.ClaudeSessionID == "" {
				t.Fatal("the turn left no session, so the write that keeps one was not tested")
			}
			if !job.SessionInJobFolder {
				t.Errorf("the job did not save that its session began in the job's folder, the repository %q", repo)
			}
		})
	}
}

// The job's folder was moved (the repository is now somewhere else) or deleted: a follow-up gets the
// folder nairid computes for the job today, never where nairid was started.
func TestAFollowUpOfAJobWhoseFolderMovedOrIsGoneGetsTodaysJobFolder(t *testing.T) {
	movedRepo := filepath.Join(t.TempDir(), "acme-api")
	goneWorktree := filepath.Join(t.TempDir(), "worktrees", "j1")
	repoContext := &models.RepositoryContext{IsRepoMode: true, RepoPath: movedRepo}
	for _, tool := range everyTool {
		handler := &MessageHandler{claudeService: &folderRecordingAgent{name: tool}}
		for _, tc := range []struct {
			name string
			job  models.JobData
			want string
		}{
			{name: "the repository moved", job: models.JobData{SessionInJobFolder: true}, want: movedRepo},
			{name: "the worktree is gone", job: models.JobData{SessionInJobFolder: true, WorktreePath: goneWorktree}, want: goneWorktree},
		} {
			if got := handler.folderForFollowUp(&tc.job, repoContext); got != tc.want {
				t.Errorf("%s, %s: the follow-up starts in %q, want %q", tool, tc.name, got, tc.want)
			}
		}
	}
}
