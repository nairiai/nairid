package handlers

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nairid/clients"
	"nairid/core"
	"nairid/internal/testsupport"
	"nairid/models"
)

type continueFixture struct {
	handler *MessageHandler
	agent   *recordingAgent
	repo    string
	git     func(dir string, args ...string) string
}

func newContinueFixture(t *testing.T, maxConcurrency string) *continueFixture {
	t.Helper()
	run := gitWithoutUserConfig(t)
	git := func(dir string, args ...string) string { return strings.TrimSpace(run(dir, args...)) }
	remote, repo := t.TempDir(), t.TempDir()
	git(remote, "init", "-q", "--bare", "-b", "main")
	git(repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("base"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(repo, "add", "README.md")
	git(repo, "commit", "-q", "-m", "base")
	git(repo, "remote", "add", "origin", remote)
	git(repo, "push", "-q", "-u", "origin", "main")

	ghDir := t.TempDir()
	testsupport.WriteScript(t, filepath.Join(ghDir, "gh"), "#!/bin/sh\necho '[]'\n")
	t.Setenv("PATH", ghDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AGENT_EXEC_USER", "")
	t.Setenv("MAX_CONCURRENCY", maxConcurrency)
	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return repo })
	agent := &recordingAgent{session: "session-1"}
	handler, _ := handlerWithOutbox(t, agent, gitClient)
	handler.appState.SetRepositoryContext(&models.RepositoryContext{IsRepoMode: true, RepoPath: repo})
	f := &continueFixture{handler: handler, agent: agent, repo: repo, git: git}
	if err := handler.handleStartConversation(context.Background(), firstMessage()); err != nil {
		t.Fatalf("first turn: %v", err)
	}
	return f
}

// endAndCleanUp is what happens to an inactive job: it is closed, and the next clean-up removes its worktree.
func (f *continueFixture) endAndCleanUp(t *testing.T) {
	t.Helper()
	if _, err := f.handler.appState.ChangeJob("j1", func(job *models.JobData) {
		job.UpdatedAt = time.Now().Add(-defaultJobIdleTime - time.Minute)
	}); err != nil {
		t.Fatal(err)
	}
	f.handler.HandleMessage(models.BaseMessage{ID: "idle", Type: models.MessageTypeCheckIdleJobs, Payload: models.CheckIdleJobsPayload{}})
	if _, open := f.handler.appState.GetJobData("j1"); open {
		t.Fatal("the inactive job is still open")
	}
	if err := f.handler.gitUseCase.CleanupOrphanedWorktrees(); err != nil {
		t.Fatal(err)
	}
}

func (f *continueFixture) reply(t *testing.T) (string, *models.JobData) {
	t.Helper()
	if err := f.handler.handleUserMessage(context.Background(), followUpMessage()); err != nil {
		t.Fatalf("reply: %v", err)
	}
	_, continues := f.agent.runs()
	if len(continues) != 1 || continues[0].sessionID != "session-1" {
		t.Fatalf("the reply did not continue the session: %+v", continues)
	}
	job, _ := f.handler.appState.GetJobData("j1")
	return continues[0].prompt, job
}

func TestAReplyToAnEndedJobContinuesItsSessionInANewWorktree(t *testing.T) {
	for name, tc := range map[string]struct {
		loseBranch func(f *continueFixture, branch string)
		newBranch  bool
	}{
		"branch here":           {func(*continueFixture, string) {}, false},
		"branch only on GitHub": {func(f *continueFixture, branch string) { f.git(f.repo, "branch", "-D", branch) }, false},
		"branch gone": {func(f *continueFixture, branch string) {
			f.git(f.repo, "branch", "-D", branch)
			f.git(f.repo, "push", "-q", "origin", "--delete", branch)
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newContinueFixture(t, "2")
			before, _ := f.handler.appState.GetJobData("j1")
			if err := os.WriteFile(filepath.Join(before.WorktreePath, "work.txt"), []byte("work"), 0o600); err != nil {
				t.Fatal(err)
			}
			f.git(before.WorktreePath, "add", "work.txt")
			f.git(before.WorktreePath, "commit", "-q", "-m", "work")
			f.git(before.WorktreePath, "push", "-q", "-u", "origin", before.BranchName)
			f.endAndCleanUp(t)
			if _, err := os.Stat(before.WorktreePath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the clean-up left the worktree: %v", err)
			}
			tc.loseBranch(f, before.BranchName)

			prompt, job := f.reply(t)

			if job.WorktreePath != before.WorktreePath {
				t.Errorf("worktree moved from %s to %s, where the session is not found", before.WorktreePath, job.WorktreePath)
			}
			if got := f.git(job.WorktreePath, "branch", "--show-current"); got != job.BranchName || (got != before.BranchName) != tc.newBranch {
				t.Errorf("on branch %s, job says %s, was %s", got, job.BranchName, before.BranchName)
			}
			if _, err := os.Stat(filepath.Join(job.WorktreePath, "work.txt")); (err == nil) == tc.newBranch {
				t.Errorf("committed work in the new worktree: %v", err)
			}
			if !strings.Contains(prompt, "You are on branch "+job.BranchName+".") || !strings.Contains(prompt, followUpText) {
				t.Errorf("prompt does not tell about the new worktree:\n%s", prompt)
			}
		})
	}
}

func TestReplyRebuildsAWorktreeGitAndTheDiskDisagreeOn(t *testing.T) {
	for name, tc := range map[string]struct {
		lose     func(f *continueFixture, worktree string) error
		keepsOld bool
	}{
		"folder gone": {func(_ *continueFixture, worktree string) error { return os.RemoveAll(worktree) }, false},
		"git forgot it": {func(f *continueFixture, _ string) error {
			return os.RemoveAll(filepath.Join(f.repo, ".git", "worktrees"))
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newContinueFixture(t, "2")
			before, _ := f.handler.appState.GetJobData("j1")
			if err := os.WriteFile(filepath.Join(before.WorktreePath, "draft.txt"), []byte("draft"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := tc.lose(f, before.WorktreePath); err != nil {
				t.Fatal(err)
			}

			prompt, job := f.reply(t)

			if job.WorktreePath != before.WorktreePath || f.git(job.WorktreePath, "branch", "--show-current") != job.BranchName {
				t.Errorf("job ended as %+v", job)
			}
			if err := f.handler.gitUseCase.CleanupOrphanedWorktrees(); err != nil {
				t.Fatal(err)
			}
			kept, _ := filepath.Glob(before.WorktreePath + ".old-*")
			if !tc.keepsOld {
				if len(kept) != 0 {
					t.Errorf("kept %v", kept)
				}
				return
			}
			if len(kept) != 1 || !strings.Contains(prompt, kept[0]) {
				t.Fatalf("kept %v, prompt:\n%s", kept, prompt)
			}
			if _, err := os.Stat(filepath.Join(kept[0], "draft.txt")); err != nil {
				t.Errorf("the uncommitted file is lost: %v", err)
			}
		})
	}
}

func TestAReplyInTheSharedCloneGetsANewBranchWhenItsOwnIsGone(t *testing.T) {
	f := newContinueFixture(t, "1")
	before, _ := f.handler.appState.GetJobData("j1")
	f.endAndCleanUp(t)
	f.git(f.repo, "checkout", "-q", "main")
	f.git(f.repo, "branch", "-D", before.BranchName)

	prompt, job := f.reply(t)

	if job.BranchName == before.BranchName || f.git(f.repo, "branch", "--show-current") != job.BranchName ||
		!strings.Contains(prompt, job.BranchName) {
		t.Errorf("job on %s, was %s, prompt:\n%s", job.BranchName, before.BranchName, prompt)
	}
}

func TestAReplyWithNothingRemovedGetsNoNote(t *testing.T) {
	f := newContinueFixture(t, "2")
	if prompt, _ := f.reply(t); strings.Contains(prompt, "FYI") {
		t.Errorf("prompt:\n%s", prompt)
	}
}

func TestOnlyAMissingSessionStartsANewOne(t *testing.T) {
	for name, tc := range map[string]struct {
		failure    error
		startsOver bool
	}{
		"missing session": {&core.ErrSessionMissing{SessionID: "session-1", Err: errors.New("exit status 1")}, true},
		"usage limit":     {errors.New("You've hit your usage limit"), false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newContinueFixture(t, "2")
			before, _ := f.handler.appState.GetJobData("j1")
			f.agent.session = "session-2"
			f.agent.onRun = func(context.Context, string) error {
				f.agent.onRun = nil
				return tc.failure
			}
			payload := followUpMessage().Payload.(models.UserMessagePayload)
			payload.PreviousMessages = []models.PreviousMessage{{Message: "test1: the earlier request"}}
			err := f.handler.handleUserMessage(context.Background(), models.BaseMessage{ID: "msg_2", Type: models.MessageTypeUserMessage, Payload: payload})

			starts, _ := f.agent.runs()
			job, _ := f.handler.appState.GetJobData("j1")
			if !tc.startsOver {
				if err == nil || len(starts) != 1 || job.ClaudeSessionID != "session-1" {
					t.Fatalf("err %v, %d starts, session %s", err, len(starts), job.ClaudeSessionID)
				}
				return
			}
			if err != nil || len(starts) != 2 {
				t.Fatalf("err %v, %d starts", err, len(starts))
			}
			if job.ClaudeSessionID != "session-2" || job.WorktreePath != before.WorktreePath || job.BranchName != before.BranchName {
				t.Errorf("job ended as %+v", job)
			}
			for _, want := range []string{"this is a new session", "the earlier request", followUpText} {
				if !strings.Contains(starts[1].prompt, want) {
					t.Errorf("no %q in the prompt:\n%s", want, starts[1].prompt)
				}
			}
			if starts[1].systemPrompt != starts[0].systemPrompt {
				t.Errorf("the new session has other instructions:\n%s\n\nfirst:\n%s", starts[1].systemPrompt, starts[0].systemPrompt)
			}
		})
	}
}

func TestJobIdleTime(t *testing.T) {
	for value, want := range map[string]time.Duration{
		"": defaultJobIdleTime, "2m": 2 * time.Minute, "5s": defaultJobIdleTime, "soon": defaultJobIdleTime,
	} {
		t.Setenv(jobIdleTimeEnv, value)
		if got := JobIdleTime(); got != want {
			t.Errorf("%q gives %s, want %s", value, got, want)
		}
	}
}
