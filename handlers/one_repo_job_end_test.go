package handlers

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nairid/internal/testsupport"
	"nairid/models"
)

func (r *safetyNetRepo) workInAnotherRepo() {
	r.t.Helper()
	remote, repo := r.t.TempDir(), r.t.TempDir()
	testsupport.RepoOnBareRemote(r.t, remote, repo)
	r.handler.gitUseCase.GetGitClient().SetRepoPathProvider(func() string { return repo })
	r.handler.appState.SetRepositoryContext(&models.RepositoryContext{IsRepoMode: true, RepoPath: repo})
}

func (r *safetyNetRepo) workWithoutRepo() {
	r.handler.gitUseCase.GetGitClient().SetRepoPathProvider(func() string { return "" })
	r.handler.appState.SetRepositoryContext(&models.RepositoryContext{})
}

func (r *safetyNetRepo) workInItsRepo() {
	r.handler.gitUseCase.GetGitClient().SetRepoPathProvider(func() string { return r.repo })
	r.handler.appState.SetRepositoryContext(&models.RepositoryContext{IsRepoMode: true, RepoPath: r.repo})
}

func endReasons(r *safetyNetRepo) []string {
	r.box.flush()
	var reasons []string
	for _, msg := range r.box.ofType(models.MessageTypeJobComplete) {
		reasons = append(reasons, msg.Payload.(models.JobCompletePayload).Reason)
	}
	return reasons
}

func requireJobEnded(t *testing.T, r *safetyNetRepo, agent *turnScriptAgent, turns int) {
	t.Helper()
	if got := endReasons(r); !slices.Equal(got, []string{oneRepoJobEndsText}) {
		t.Errorf("the job ended with %q, want once %q", got, oneRepoJobEndsText)
	}
	if _, exists := r.handler.appState.GetJobData("j1"); exists {
		t.Error("the job is still saved")
	}
	if agent.done != turns {
		t.Errorf("%d turns ran, want %d", agent.done, turns)
	}
}

func TestAJobWithOneRepoEndsWhenTheAgentsRepoChanged(t *testing.T) {
	for _, setup := range safetyNetSetups {
		for _, mode := range []models.AgentMode{models.AgentModeExecute, models.AgentModeAsk} {
			for name, change := range map[string]struct{ before, after func(r *safetyNetRepo) }{
				"another repo":                   {(*safetyNetRepo).workInItsRepo, (*safetyNetRepo).workInAnotherRepo},
				"no repo":                        {(*safetyNetRepo).workInItsRepo, (*safetyNetRepo).workWithoutRepo},
				"a repo, and it began with none": {(*safetyNetRepo).workWithoutRepo, (*safetyNetRepo).workInItsRepo},
			} {
				t.Run(setup.name+", "+string(mode)+", "+name, func(t *testing.T) {
					agent := &turnScriptAgent{}
					r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
					change.before(r)
					r.start("j1", "cmsg_1", mode)
					change.after(r)

					if told := r.reply("j1", "cmsg_2"); len(told) != 0 {
						t.Errorf("the thread got %q beside the end of the job", told)
					}

					requireJobEnded(t, r, agent, 1)
				})
			}
		}
	}
}

func TestAJobWithOneRepoGoesOnWhileTheAgentHasItsRepo(t *testing.T) {
	for _, setup := range safetyNetSetups {
		for name, change := range map[string]func(t *testing.T, r *safetyNetRepo){
			"nothing changed": func(*testing.T, *safetyNetRepo) {},
			"its branch is only on origin": func(t *testing.T, r *safetyNetRepo) {
				if setup.maxConcurrency != "1" {
					t.Skip("a worktree holds its branch")
				}
				branch := r.job("j1").BranchName
				r.git(r.repo, "checkout", "-q", "main")
				r.git(r.repo, "branch", "-q", "-D", branch)
			},
			"a repo added beside it": func(_ *testing.T, r *safetyNetRepo) { r.handler.jobFolders = fakeJobFolders{} },
		} {
			t.Run(setup.name+", "+name, func(t *testing.T) {
				agent := &turnScriptAgent{}
				r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
				agent.turns = []func(string){writeIn(t, "fix.txt")}
				r.start("j1", "cmsg_1", models.AgentModeExecute)
				change(t, r)

				r.reply("j1", "cmsg_2")

				if got := endReasons(r); len(got) != 0 || agent.done != 2 {
					t.Errorf("the job ended with %q after %d turns, want it to go on", got, agent.done)
				}
			})
		}
	}
}

func TestAJobThatBeganWithoutARepoGoesOnWithoutOne(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	r.workWithoutRepo()
	r.start("j1", "cmsg_1", models.AgentModeExecute)

	r.reply("j1", "cmsg_2")

	if got := endReasons(r); len(got) != 0 || agent.done != 2 {
		t.Errorf("the job ended with %q after %d turns, want it to go on", got, agent.done)
	}
}

func TestAJobWithOneRepoIsNotEndedWhenGitCannotTell(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			if err := os.Rename(filepath.Join(r.repo, ".git"), filepath.Join(r.repo, "away")); err != nil {
				t.Fatal(err)
			}

			_ = r.handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_2"))

			if got := endReasons(r); len(got) != 0 {
				t.Errorf("the job ended with %q", got)
			}
			r.job("j1")
		})
	}
}

// A first turn that never got a session has nothing to go on with, so its next message starts it over where
// the agent works now, as before.
func TestAJobWithoutASessionStartsOverWhereTheAgentWorksNow(t *testing.T) {
	for name, change := range map[string]func(*safetyNetRepo){
		"another repo": (*safetyNetRepo).workInAnotherRepo,
		"no repo":      (*safetyNetRepo).workWithoutRepo,
	} {
		t.Run(name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, "1", agent)
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			if _, err := r.handler.appState.ChangeJob("j1", func(job *models.JobData) { job.ClaudeSessionID = "" }); err != nil {
				t.Fatal(err)
			}
			change(r)

			if err := r.handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_2")); err != nil {
				t.Fatalf("the message failed: %v", err)
			}

			if got := endReasons(r); len(got) != 0 {
				t.Errorf("the job ended with %q, want it to start over", got)
			}
			if agent.done != 2 {
				t.Errorf("%d turns ran, want 2", agent.done)
			}
		})
	}
}

// With several jobs at a time such a job cannot start over: its folder of the other repo is in the way.
func TestAJobWithoutASessionEndsWhenItsFolderIsOfAnotherRepo(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	if _, err := r.handler.appState.ChangeJob("j1", func(job *models.JobData) { job.ClaudeSessionID = "" }); err != nil {
		t.Fatal(err)
	}
	r.workInAnotherRepo()

	if err := r.handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_2")); err != nil {
		t.Fatalf("the message failed: %v", err)
	}

	requireJobEnded(t, r, agent, 1)
}

// A job without a session whose folder is gone has nothing in its way, so it starts over as before.
func TestAJobWithoutASessionStartsOverWhenItsFolderIsGone(t *testing.T) {
	for name, change := range map[string]func(*safetyNetRepo){
		"another repo":  (*safetyNetRepo).workInAnotherRepo,
		"the same repo": func(*safetyNetRepo) {},
	} {
		t.Run(name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, "2", agent)
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			if _, err := r.handler.appState.ChangeJob("j1", func(job *models.JobData) { job.ClaudeSessionID = "" }); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(r.job("j1").WorktreePath); err != nil {
				t.Fatal(err)
			}
			r.git(r.repo, "worktree", "prune")
			change(r)

			if err := r.handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_2")); err != nil {
				t.Fatalf("the message failed: %v", err)
			}

			if got := endReasons(r); len(got) != 0 {
				t.Errorf("the job ended with %q, want it to start over", got)
			}
			if agent.done != 2 {
				t.Errorf("%d turns ran, want 2", agent.done)
			}
		})
	}
}

// Work that is not on GitHub when the agent's repo changes is pushed to the job's own repo, or kept in its
// clone with the thread told: a later start removes the folder of a job that ended.
func TestAJobWithOneRepoKeepsItsWorkWhenItEnds(t *testing.T) {
	for _, c := range []struct {
		name         string
		change       func(r *safetyNetRepo)
		refuse, onGH bool
	}{
		{"another repo", (*safetyNetRepo).workInAnotherRepo, false, true},
		{"another repo, the push is refused", (*safetyNetRepo).workInAnotherRepo, true, false},
		{"no repo", (*safetyNetRepo).workWithoutRepo, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, "2", agent)
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			leaveCutShortTurn(t, r, false, r.job("j1").UpdatedAt)
			branch := r.job("j1").BranchName
			r.refuseEveryPush(c.refuse)
			c.change(r)

			told := strings.Join(r.reply("j1", "cmsg_2"), "\n") + strings.Join(noticesForJob(r, "j1"), "\n")

			requireJobEnded(t, r, agent, 1)
			for _, file := range []string{"cut-commit.txt", "cut-file.txt"} {
				if onGitHub := r.remoteHas(branch, file); onGitHub != c.onGH {
					t.Errorf("%s on GitHub's %s: %v, want %v", file, branch, onGitHub, c.onGH)
				}
				if !c.onGH && !keptLocally(r, file) {
					t.Errorf("%s is in no branch and no ref of the job's clone", file)
				}
			}
			if couldNot := strings.Contains(told, "could not save"); couldNot == c.onGH {
				t.Errorf("the thread got %q", told)
			}
		})
	}
}

// A job that went to another agent is that agent's: it is not ended here, and nothing of it is pushed or told.
func TestAJobWithOneRepoThatWentToAnotherAgentIsNotEndedHere(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	leaveCutShortTurn(t, r, false, r.job("j1").UpdatedAt)
	branch := r.job("j1").BranchName
	r.workInAnotherRepo()
	r.handler.turns.mu.Lock()
	r.handler.turns.released["j1"] = true
	r.handler.turns.mu.Unlock()

	if err := r.handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_2")); err != nil {
		t.Fatalf("the message failed: %v", err)
	}

	if got := endReasons(r); len(got) != 0 {
		t.Errorf("the job ended here with %q", got)
	}
	if r.remoteHas(branch, "cut-commit.txt") {
		t.Error("its work was pushed")
	}
	if told := noticesForJob(r, "j1"); len(told) != 0 {
		t.Errorf("the thread got %q", told)
	}
	if agent.done != 1 {
		t.Errorf("%d turns ran, want 1", agent.done)
	}
}

// A start after the agent's repo changed drops a job whose turn was cut short. Its work is saved first.
func TestAStartAfterTheAgentsRepoChangedSavesTheWorkOfACutTurn(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	branch := r.job("j1").BranchName
	leaveCutShortTurn(t, r, false, r.job("j1").UpdatedAt)
	r.workInAnotherRepo()

	recoverAtStart(t, r)

	if _, exists := r.handler.appState.GetJobData("j1"); exists {
		t.Error("the job is still saved")
	}
	for _, file := range []string{"cut-commit.txt", "cut-file.txt"} {
		if !r.remoteHas(branch, file) {
			t.Errorf("%s is not on GitHub's %s", file, branch)
		}
	}
	if told := noticesForJob(r, "j1"); !slices.Contains(told, notResumedText) {
		t.Errorf("the thread got %q, want %q in it", told, notResumedText)
	}
}

// A start that finds the job's folder gone has nothing left to keep, so the thread is not told of kept work.
func TestAStartThatFindsTheJobsFolderGoneTellsOfNoKeptWork(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	job := r.job("j1")
	leaveCutShortTurn(t, r, false, job.UpdatedAt)
	if err := os.RemoveAll(job.WorktreePath); err != nil {
		t.Fatal(err)
	}
	r.workInAnotherRepo()

	recoverAtStart(t, r)

	if _, exists := r.handler.appState.GetJobData("j1"); exists {
		t.Error("the job is still saved")
	}
	if told := noticesForJob(r, "j1"); !slices.Equal(told, []string{notResumedText}) {
		t.Errorf("the thread got %q, want only %q", told, notResumedText)
	}
}
