//go:build !windows

package handlers

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"nairid/models"
)

// knowTheirDefaultBranch makes the fixture's clones know origin's default branch, as every clone made by git
// clone does.
func (f *jobFolderFixture) knowTheirDefaultBranch() {
	for _, clone := range f.clones {
		f.git(clone, "remote", "set-head", "origin", "main")
	}
}

// commitAndPushIn is an agent that commits a file in one repo folder of the job folder and pushes its branch
// itself. The commit is dated a second on, as a real agent commits seconds after its job began.
func (f *jobFolderFixture) commitAndPushIn(t *testing.T, repo, name string) func(string) {
	return func(folder string) {
		dir := filepath.Join(folder, repo)
		writeIn(t, name)(dir)
		f.git(dir, "add", name)
		commit := exec.Command("git", "commit", "-q", "-m", "agent: "+name)
		commit.Dir = dir
		commit.Env = append(os.Environ(), "GIT_COMMITTER_DATE="+time.Now().Add(time.Second).Format(time.RFC3339))
		if out, err := commit.CombinedOutput(); err != nil {
			t.Errorf("%v %s", err, out)
			return
		}
		f.git(dir, "push", "-q", "-u", "origin", "HEAD")
	}
}

// The agent pushed its work in one repo and opened no PR. The thread is told once where the work is, with the
// repo named, as in a job with one repo: not again while nothing changed, not after a restart, and not when the
// agent pushes more to the same branch. The other repo gets no line.
func TestAnAgentThatPushedButOpenedNoPRInAJobFolderGetsTheWorkSavedLineOfThatRepoOnce(t *testing.T) {
	f := newJobFolderFixture(t)
	f.knowTheirDefaultBranch()
	told := 0
	f.agent.duringRun = f.commitAndPushIn(t, "acme/web", "fix.txt")
	f.start(t, "j1", "cmsg_1")
	branch := f.job(t, "j1").Repos[1].BranchName

	want := []string{fmt.Sprintf(repoWorkSavedText, branchInRepo(branch, "acme/web"))}
	if got := f.newTexts(t, &told); !slices.Equal(got, want) {
		t.Fatalf("turn 1 told %q, want %q", got, want)
	}
	if job := f.job(t, "j1"); job.Repos[1].WorkSavedTold != branch || job.Repos[0].WorkSavedTold != "" || job.WorkSavedTold != "" {
		t.Errorf("the job is stored as told %q, acme/api %q and acme/web %q; want only acme/web on %s",
			job.WorkSavedTold, job.Repos[0].WorkSavedTold, job.Repos[1].WorkSavedTold, branch)
	}

	f.agent.duringRun = nil
	f.reply(t, "j1", "cmsg_2")
	if got := f.newTexts(t, &told); len(got) != 0 {
		t.Errorf("nothing new told %q, want nothing", got)
	}

	f.restart(t)
	told = 0
	f.agent.duringRun = f.commitAndPushIn(t, "acme/web", "more.txt")
	f.reply(t, "j1", "cmsg_3")
	if got := f.newTexts(t, &told); len(got) != 0 {
		t.Errorf("more pushed to %s after a restart told %q, want nothing", branch, got)
	}
	if !gitSucceeds(f.remoteOf(t, f.web), "cat-file", "-e", "refs/heads/"+branch+":more.txt") {
		t.Error("the agent's second push is not on GitHub")
	}
}

// Each repo the agent pushed without a PR gets its line, in one message.
func TestAnAgentThatPushedInTwoReposOfAJobFolderGetsOneLinePerRepo(t *testing.T) {
	f := newJobFolderFixture(t)
	f.knowTheirDefaultBranch()
	told := 0
	pushWeb := f.commitAndPushIn(t, "acme/web", "w.txt")
	pushAPI := f.commitAndPushIn(t, "acme/api", "a.txt")
	f.agent.duringRun = func(folder string) { pushAPI(folder); pushWeb(folder) }

	f.start(t, "j1", "cmsg_1")

	job := f.job(t, "j1")
	want := []string{fmt.Sprintf(repoWorkSavedText, branchInRepo(job.Repos[0].BranchName, "acme/api")) + "\n" +
		fmt.Sprintf(repoWorkSavedText, branchInRepo(job.Repos[1].BranchName, "acme/web"))}
	if got := f.newTexts(t, &told); !slices.Equal(got, want) {
		t.Errorf("the turn told %q, want %q", got, want)
	}
}

// No line when the branch has or had a PR, when the agent pushed nothing of this job, or after nairid already
// told the thread the work of that branch is saved.
func TestNoAgentPushedLineInAJobFolderWhenThereIsNothingNewToTell(t *testing.T) {
	t.Run("a PR the branch had", func(t *testing.T) {
		f := newJobFolderFixture(t)
		f.knowTheirDefaultBranch()
		f.answerPRsByState(t)
		f.allPRs(t, "web", `[{"number":41,"state":"CLOSED","isCrossRepository":false}]`)
		told := 0
		f.agent.duringRun = f.commitAndPushIn(t, "acme/web", "fix.txt")
		f.start(t, "j1", "cmsg_1")
		if got := f.newTexts(t, &told); len(got) != 0 {
			t.Errorf("the turn told %q, want nothing", got)
		}
	})
	t.Run("nairid told it saved the branch", func(t *testing.T) {
		f := newJobFolderFixture(t)
		f.knowTheirDefaultBranch()
		told := 0
		f.agent.writeTo = "acme/web"
		f.start(t, "j1", "cmsg_1")
		f.agent.writeTo = ""
		branch := f.job(t, "j1").Repos[1].BranchName
		if got, want := f.newTexts(t, &told), []string{fmt.Sprintf(repoWorkSavedText, branchInRepo(branch, "acme/web"))}; !slices.Equal(got, want) {
			t.Fatalf("turn 1 told %q, want %q", got, want)
		}
		f.agent.duringRun = f.commitAndPushIn(t, "acme/web", "more.txt")
		f.reply(t, "j1", "cmsg_2")
		if got := f.newTexts(t, &told); len(got) != 0 {
			t.Errorf("the agent's push to the branch nairid saved told %q, want nothing", got)
		}
	})
	t.Run("a look-only job", func(t *testing.T) {
		f := newJobFolderFixture(t)
		f.knowTheirDefaultBranch()
		told := 0
		f.agent.duringRun = f.commitAndPushIn(t, "acme/web", "look.txt")
		start := startOf("j1", "cmsg_1")
		payload := start.Payload.(models.StartConversationPayload)
		payload.Mode = models.AgentModeAsk
		start.Payload = payload
		if err := f.handler.handleStartConversation(t.Context(), start); err != nil {
			t.Fatal(err)
		}
		if got := f.newTexts(t, &told); len(got) != 0 {
			t.Errorf("the look-only turn told %q, want nothing", got)
		}
	})
}

// In secure mode the line is the plain one: the agent did push by itself. The secure-mode text still comes with
// the first save nairid makes.
func TestInSecureModeAnAgentThatPushedInAJobFolderGetsThePlainLine(t *testing.T) {
	f := newJobFolderFixture(t)
	f.knowTheirDefaultBranch()
	f.handler.SetSecureMode(true)
	told := 0
	f.agent.duringRun = f.commitAndPushIn(t, "acme/web", "fix.txt")
	f.start(t, "j1", "cmsg_1")
	branch := f.job(t, "j1").Repos[1].BranchName
	if got, want := f.newTexts(t, &told), []string{fmt.Sprintf(repoWorkSavedText, branchInRepo(branch, "acme/web"))}; !slices.Equal(got, want) {
		t.Fatalf("turn 1 told %q, want %q", got, want)
	}

	f.turnLeaving(t, "j1", "cmsg_2", "acme/api/a.txt")
	apiBranch := f.job(t, "j1").Repos[0].BranchName
	want := []string{fmt.Sprintf(repoWorkSavedText, branchInRepo(apiBranch, "acme/api")) + "\n" + fmt.Sprintf(secureModeText, secureModeDocsURL)}
	if got := f.newTexts(t, &told); !slices.Equal(got, want) {
		t.Errorf("nairid's first save told %q, want %q", got, want)
	}
}
