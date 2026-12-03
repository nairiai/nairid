package handlers

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/gammazero/workerpool"

	"nairid/models"
)

// leaveCutShortTurn makes job j1 look as nairid left it when it died during a turn: in progress, its work
// maybe not on GitHub, and a commit and a file in its folder. sessionLess is a first turn cut short before the
// tool printed a session.
func leaveCutShortTurn(t *testing.T, r *safetyNetRepo, sessionLess bool, updatedAt time.Time) {
	t.Helper()
	_, err := r.handler.appState.ChangeJob("j1", func(job *models.JobData) {
		job.Status, job.UnsavedWork, job.LastTurnAt, job.UpdatedAt = models.JobStatusInProgress, true, time.Now(), updatedAt
		if sessionLess {
			job.ClaudeSessionID = ""
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := r.job("j1").WorktreePath
	if dir == "" {
		dir = r.repo
	}
	commitIn(t, r.git, "cut-commit.txt")(dir)
	writeIn(t, "cut-file.txt")(dir)
}

func requireCutShortWorkOnGitHub(t *testing.T, r *safetyNetRepo, branch string, toldBefore int) {
	t.Helper()
	for _, file := range []string{"cut-commit.txt", "cut-file.txt"} {
		if !r.remoteHas(branch, file) {
			t.Errorf("%s is not on GitHub's %s; branches with it: %v", file, branch, remoteBranchesWith(r, file))
		}
	}
	want := "Work saved on branch " + branch + ". No PR is open."
	told := noticesForJob(r, "j1")[toldBefore:]
	if count := len(slices.DeleteFunc(slices.Clone(told), func(text string) bool { return text != want })); count != 1 {
		t.Errorf("the thread got %q, want %q once", told, want)
	}
}

// A first turn cut short before the tool printed a session runs again as a new start. With several jobs at a
// time that start makes a new folder for the job; the work the cut turn left in the old one is saved to GitHub
// first, and the thread is told once where it is.
func TestAStartRunAgainSavesTheWorkOfTheCutTurnBeforeItsFolderGoes(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	agent.turns = []func(string){func(string) {}, func(string) {}}
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	branch := r.job("j1").BranchName
	mainBefore := r.git(r.remote, "rev-parse", "refs/heads/main")
	leaveCutShortTurn(t, r, true, time.Now())
	told := len(noticesForJob(r, "j1"))

	if err := r.handler.handleStartConversation(context.Background(), startOf("j1", "cmsg_1")); err != nil {
		t.Fatalf("the start run again: %v", err)
	}

	requireCutShortWorkOnGitHub(t, r, branch, told)
	if got := r.git(r.remote, "rev-parse", "refs/heads/main"); got != mainBefore {
		t.Error("the default branch moved")
	}
}

// A job left in progress for more than a day is not run again at start, and its folder goes. Its work is saved
// to GitHub first, and the thread is told once where it is, before it is told the job was not resumed.
func TestAJobTooOldToRecoverSavesItsWorkBeforeItIsDropped(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			agent.turns = []func(string){func(string) {}}
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			branch := r.job("j1").BranchName
			leaveCutShortTurn(t, r, false, time.Now().Add(-25*time.Hour))
			told := len(noticesForJob(r, "j1"))

			pool := workerpool.New(1)
			dispatcher := NewJobDispatcher(r.handler, pool, r.handler.appState)
			r.handler.SetJobEvictor(dispatcher)
			RecoverJobs(r.handler.appState, r.handler.gitUseCase, dispatcher, r.handler)
			pool.StopWait()
			waitForRecoveryPosts()

			requireCutShortWorkOnGitHub(t, r, branch, told)
			after := noticesForJob(r, "j1")[told:]
			if len(after) == 0 || after[len(after)-1] != "The agent restarted and could not resume this conversation. Please send your message again." {
				t.Errorf("the thread got %q, want the not-resumed line last", after)
			}
			if _, exists := r.handler.appState.GetJobData("j1"); exists {
				t.Error("the job is still saved")
			}
		})
	}
}
