package handlers

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"nairid/clients"
	"nairid/models"
	"nairid/usecases"
)

// Every GitLab text, letter for letter.
func TestTheGitLabTexts(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{mergeRequestOpenedText("https://gitlab.com/g/p/-/merge_requests/12"), "Agent opened a [merge request](https://gitlab.com/g/p/-/merge_requests/12)"},
		{gitLabWords.workSavedNotice("nairid/fix", true, false), "Work saved on branch nairid/fix. No merge request is open."},
		{gitLabWords.workSavedNotice("nairid/fix", false, false), "Work saved on branch nairid/fix."},
		{gitLabWords.workSavedNotice("nairid/fix", true, true), "Work saved on branch nairid/fix. No merge request is open. " +
			"This agent runs in secure mode, so it cannot push or open MRs by itself. How to allow it: https://nairi.ai/docs/help/secure-mode-pull-requests"},
		{gitLabWords.couldNotSaveNotice(fmt.Errorf("push: %w", usecases.ErrPushRefused)), "Nairi could not save this work to GitLab: the push was refused. " +
			"It is still in the agent's folder. Mention the agent in this thread and ask it to push the work."},
		{gitLabWords.couldNotSaveNotice(errors.New("exit status 128")), "Nairi could not save this work to GitLab: git failed. " +
			"It is still in the agent's folder. Mention the agent in this thread and ask it to push the work."},
		{gitLabWords.pullNotUndoneNotice(), "Nairi cannot start this turn: the agent's folder could not be brought up to date with GitLab, " +
			"and that could not be undone. " + folderHelpText()},
		{fmt.Sprintf(gitLabWords.pullConflict, "nairid/fix"), "The old branch got new commits on GitLab that conflict with your work, " +
			"so your work, with all its commits and files, moved to a fresh branch. You are on a fresh branch. The old branch was nairid/fix. " +
			"Its MR, if it has one, does not get these commits."},
		{gitLabWords.lookOnlyWarning(usecases.LookOnlyTurn{LookOnlyChanges: clients.LookOnlyChanges{Committed: true, CommitBranch: "nairid/fix", Pushed: []string{"nairid/fix"}}, OpenedPR: true}), "This is a look-only job, but the agent made a commit on branch nairid/fix and pushed it and opened a merge request."},
		{gitLabWords.lookOnlyWarning(usecases.LookOnlyTurn{OpenedPR: true}), "This is a look-only job, but the agent opened a merge request."},
		{fmt.Sprintf(gitLabWords.requestEnded, 12, "merged", "nairid/fix"), "MR !12 was merged. You are on a fresh branch. The old branch was nairid/fix."},
		{fmt.Sprintf(gitLabWords.branchDeleted, "nairid/fix"), "The branch of this job was deleted on GitLab. You are on a fresh branch. The old branch was nairid/fix."},
		{fmt.Sprintf(repoMergeRequestEndedNote, 12, "closed", "group/project", "nairid/fix"), "MR !12 was closed. You are on a fresh branch in group/project. The old branch was nairid/fix."},
		{fmt.Sprintf(gitLabRepoWorkSavedText, "branch nairid/fix in group/project"), "Work saved on branch nairid/fix in group/project. No merge request is open."},
		{fmt.Sprintf(gitLabRepoCouldNotSaveText, "group/project", "the push was refused"), "Nairi could not save the work in group/project to GitLab: the push was refused. " +
			"It is still in the agent's folder. Mention the agent in this thread and ask it to push the work."},
		{fmt.Sprintf(gitLabOutsideFilesText, "notes.txt"), "Files outside the repositories were not saved to GitLab: notes.txt. They are still in the agent's folder."},
		{gitLabOutsideFilesUnnamedText, "Files outside the repositories were not saved to GitLab. They are still in the agent's folder."},
		{fmt.Sprintf(gitLabJobEndedUnsavedText, "branch nairid/fix in group/project"), "Nairi could not save all the work of this job to GitLab before it ended. " +
			"It is still in the agent's folder, on branch nairid/fix in group/project."},
		{fmt.Sprintf(gitLabJobEndedFolderGoneText, "branch nairid/fix in group/project"), "Nairi could not save all the work of this job to GitLab before it ended. " +
			"What is left of it is still on the agent, on branch nairid/fix in group/project."},
	} {
		if c.got != c.want {
			t.Errorf("got\n%q\nwant\n%q", c.got, c.want)
		}
	}
}

func TestOnlyARepoOnGitLabGetsGitLabsWords(t *testing.T) {
	for _, address := range []clients.RepoAddress{
		{},
		{Kind: clients.RepoKindOther, Host: "github.com", Path: "acme/api"},
		{Kind: clients.RepoKindOther, Host: "gitlab.example.com:8443", Path: "group/project"},
	} {
		if wordsOf(address) != gitHubWords {
			t.Errorf("%+v gets GitLab's words", address)
		}
	}
	if wordsOf(homeRepoAt(t, gitLabHomeAddress)) != gitLabWords {
		t.Errorf("a repo on GitLab gets GitHub's words")
	}
}

// The merge request is kept under its own keys, also over a restart, and named in GitLab's words: its card, its
// commit lines, the line of the rules that names the job's open merge request.
func TestAMergeRequestIsKeptUnderItsOwnKeysAndNamedInGitLabsWords(t *testing.T) {
	var statePath string
	t.Cleanup(models.SetAfterPersistForTest(func(path string) { statePath = path }))
	r := newFreshBranchRepo(t, "2")
	g := onGitLab(t, r.safetyNetRepo, glabLoggedIn, "nairid_test")
	r.agent.turns = []func(string){
		func(dir string) {
			commitIn(t, r.git, "fix.txt")(dir)
			r.git(dir, "push", "-q", "-u", "origin", "HEAD")
			g.openMergeRequests(mergeRequestNow("opened"))
		},
		writeIn(t, "more.txt"),
		writeIn(t, "last.txt"),
	}
	link := mergeRequestPage("12")
	commitLine := func(branch string) string {
		commit := r.git(r.remote, "rev-parse", "refs/heads/"+branch)
		return "New commit added: [" + commit[:7] + "](" + gitLabProjectPage + "/-/commit/" + commit + ") in [!12](" + link + ")"
	}

	first := r.start("j1", "cmsg_1", models.AgentModeExecute)
	job := r.job("j1")
	second := r.reply("j1", "cmsg_2")
	secondLine := commitLine(job.BranchName)
	message, system := r.agent.lastTurn()
	restartFromStateFile(t, r.safetyNetRepo, statePath)
	onGitLab(t, r.safetyNetRepo, glabLoggedIn, "nairid_test").openMergeRequests(mergeRequestNow("opened"))
	third := r.reply("j1", "cmsg_3")

	if want := "Agent opened a [merge request](" + link + ")"; len(first) != 1 || first[0] != want {
		t.Errorf("turn 1: %q, want only %q", first, want)
	}
	if job.MergeRequestID != "12" || len(job.MergeRequests) != 1 || job.MergeRequests[0] != (models.JobPullRequest{Number: 12, URL: link}) {
		t.Errorf("the job keeps merge request %q %+v, want !12 with its link", job.MergeRequestID, job.MergeRequests)
	}
	if job.PullRequestID != "" || len(job.PullRequests) != 0 {
		t.Errorf("the job keeps a PR %q %+v, want none", job.PullRequestID, job.PullRequests)
	}
	if len(second) != 1 || second[0] != secondLine {
		t.Errorf("turn 2: %q, want only %q", second, secondLine)
	}
	if !strings.Contains(message+system, fmt.Sprintf(openMergeRequestLine, link)) {
		t.Errorf("turn 2 is not told the job's open merge request:\n%s\n%s", message, system)
	}
	if want := commitLine(job.BranchName); len(third) != 1 || third[0] != want {
		t.Errorf("turn 3, after a restart: %q, want only %q", third, want)
	}
}

func TestAMergedMergeRequestIsNamedInTheNoteAndIsNoLongerTheJobsOpenOne(t *testing.T) {
	r := newFreshBranchRepo(t, "2")
	g := onGitLab(t, r.safetyNetRepo, glabLoggedIn, "nairid_test")
	r.agent.turns = []func(string){writeIn(t, "fix.txt"), func(string) {}}
	g.openMergeRequests(mergeRequestNow("opened"))
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	old := r.job("j1").BranchName
	r.advanceMain(old)
	g.openMergeRequests()
	g.mergeRequests(mergeRequestNow("merged"))

	r.reply("j1", "cmsg_2")

	message, system := r.agent.lastTurn()
	if note := "MR !12 was merged. You are on a fresh branch. The old branch was " + old + "."; !strings.Contains(message, note) {
		t.Errorf("the turn's message does not tell the agent %q:\n%s", note, message)
	}
	if strings.Contains(message+system, "The open MR of this job") {
		t.Errorf("the turn still names !12 as the job's open merge request")
	}
	if job := r.job("j1"); job.MergeRequestID != "" || len(job.MergeRequests) != 1 {
		t.Errorf("the job keeps merge request %q %+v, want none open and !12 known", job.MergeRequestID, job.MergeRequests)
	}
}

func TestTheThreadOfAJobOnGitLabIsToldInGitLabsWords(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	onGitLab(t, r, glabLoggedIn, "nairid_test")
	r.handler.secureMode = true
	agent.turns = []func(string){writeIn(t, "fix.txt"), writeIn(t, "more.txt")}

	first := r.start("j1", "cmsg_1", models.AgentModeExecute)
	branch := r.job("j1").BranchName
	r.refuseEveryPush(true)
	second := r.reply("j1", "cmsg_2")

	if want := "Work saved on branch " + branch + ". No merge request is open. This agent runs in secure mode, so it cannot push or open MRs by itself. " +
		"How to allow it: https://nairi.ai/docs/help/secure-mode-pull-requests"; len(first) != 1 || first[0] != want {
		t.Errorf("turn 1: %q, want only %q", first, want)
	}
	if want := "Nairi could not save this work to GitLab: the push was refused. It is still in the agent's folder. " +
		"Mention the agent in this thread and ask it to push the work."; len(second) != 1 || second[0] != want {
		t.Errorf("turn 2: %q, want only %q", second, want)
	}
}

func TestALookOnlyTurnOnGitLabIsToldItOpenedAMergeRequest(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	g := onGitLab(t, r, glabLoggedIn, "nairid_test")
	agent.turns = []func(string){func(string) {}, func(dir string) {
		commitIn(t, r.git, "look.txt")(dir)
		r.git(dir, "push", "-q", "-u", "origin", "HEAD")
		g.openMergeRequests(mergeRequestNow("opened"))
	}}
	r.start("j1", "cmsg_1", models.AgentModeAsk)

	notices := r.reply("j1", "cmsg_2")

	want := lookOnlyWarningOf + "made a commit on branch " + r.job("j1").BranchName + " and pushed it and opened a merge request."
	if got := lookOnlyWarnings(notices); len(got) != 1 || got[0] != want {
		t.Errorf("warnings %q, want %q", got, want)
	}
}

func TestAPullThatCannotBeUndoneOnGitLabIsToldInGitLabsWords(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	onGitLab(t, r, glabLoggedIn, "nairid_test")

	r.handler.tellPullNotUndone("j1", "cmsg_1")

	if got, want := r.noticesOf("cmsg_1"), gitLabWords.pullNotUndoneNotice(); len(got) != 1 || got[0] != want {
		t.Errorf("notices %q, want only %q", got, want)
	}
}

// After a conflict moves the job to a fresh branch, the agent is told in GitLab's words, and the merge request of
// the old branch is no longer the job's open one.
func TestAfterAConflictMoveOnGitLabTheOldMergeRequestIsNoLongerTheJobs(t *testing.T) {
	inner := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", inner)
	agent := recordPrompts(t, r, inner)
	g := onGitLab(t, r, glabLoggedIn, "nairid_test")
	inner.turns = []func(string){func(dir string) {
		writeText(t, dir, "f.txt", "f.txt\n")
		r.git(dir, "add", "f.txt")
		r.git(dir, "commit", "-q", "-m", "agent: f.txt")
		r.git(dir, "push", "-q", "-u", "origin", "HEAD")
		g.openMergeRequests(mergeRequestNow("opened"))
	}, func(string) {}}
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	g.openMergeRequests()
	oldBranch, _ := cutShortWithAPersonsCommit(t, r, "j1")

	second := r.reply("j1", "cmsg_2")

	job := r.job("j1")
	if want := "Work saved on branch " + job.BranchName + ". No merge request is open."; len(second) != 1 || second[0] != want {
		t.Errorf("turn 2 notices %q, want %q", second, want)
	}
	if job.MergeRequestID != "" || len(job.MergeRequests) != 1 {
		t.Errorf("the job keeps merge request %q %+v, want none open and !12 known", job.MergeRequestID, job.MergeRequests)
	}
	message, system := agent.turn(t, 2)
	if note := fmt.Sprintf(gitLabWords.pullConflict, oldBranch); !strings.Contains(message, note) {
		t.Errorf("turn 2: the agent's message does not carry %q:\n%s", note, message)
	}
	if strings.Contains(message+system, "The open MR of this job") {
		t.Errorf("turn 2: the agent is still told the old merge request is the job's")
	}
}

func TestABranchDeletedOnGitLabIsNamedInGitLabsWords(t *testing.T) {
	r := newFreshBranchRepo(t, "2")
	onGitLab(t, r.safetyNetRepo, glabLoggedIn, "nairid_test")
	r.agent.turns = []func(string){writeIn(t, "fix.txt"), func(string) {}}
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	old := r.job("j1").BranchName
	r.advanceMain(old)
	r.git(r.remote, "branch", "-q", "-D", old)

	r.reply("j1", "cmsg_2")

	message, _ := r.agent.lastTurn()
	if note := "The branch of this job was deleted on GitLab. You are on a fresh branch. The old branch was " + old + "."; !strings.Contains(message, note) {
		t.Errorf("the turn's message does not tell the agent %q:\n%s", note, message)
	}
}
