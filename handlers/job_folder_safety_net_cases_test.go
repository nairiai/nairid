package handlers

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"nairid/clients"
	"nairid/core"
	"nairid/models"
	"nairid/usecases"
)

// leave writes a file into a folder of the job folder of jobID, as the agent would.
func (f *jobFolderFixture) leave(t *testing.T, jobID, folder, name string) {
	t.Helper()
	path := filepath.Join(f.folderOf(jobID), folder, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// turnLeaving runs a follow-up whose run leaves the files named, as "acme/web/a.txt".
func (f *jobFolderFixture) turnLeaving(t *testing.T, jobID, processedMessageID string, files ...string) {
	t.Helper()
	f.agent.duringRun = func(string) {
		for _, file := range files {
			f.leave(t, jobID, filepath.Dir(file), filepath.Base(file))
		}
	}
	defer func() { f.agent.duringRun = nil }()
	f.reply(t, jobID, processedMessageID)
}

// newTexts are the system messages sent since the count told.
func (f *jobFolderFixture) newTexts(t *testing.T, told *int) []string {
	t.Helper()
	texts, _ := f.sent(t)
	got := texts[*told:]
	*told = len(texts)
	return got
}

func openPR(number int, repo string) string {
	return fmt.Sprintf(`[{"number":%d,"url":"https://github.com/%s/pull/%d","createdAt":%q,"isCrossRepository":false}]`,
		number, repo, number, time.Now().UTC().Add(time.Minute).Format(time.RFC3339))
}

func TestEachPRTheAgentOpensInAJobFolderGetsItsMessageOnceAlsoAcrossARestart(t *testing.T) {
	f := newJobFolderFixture(t)
	told := 0
	f.start(t, "j1", "cmsg_1")
	branch := f.job(t, "j1").BranchName

	f.turnLeaving(t, "j1", "cmsg_2", "acme/api/a.txt", "acme/web/w.txt")
	if got, want := f.newTexts(t, &told), []string{fmt.Sprintf(repoWorkSavedText, branchInRepo(branch, "acme/api")) + "\n" +
		fmt.Sprintf(repoWorkSavedText, branchInRepo(branch, "acme/web"))}; !slices.Equal(got, want) {
		t.Fatalf("the first turn told %q, want %q", got, want)
	}

	// The agent opens a PR in each repo during the next turn.
	f.openPRs(t, "api", openPR(3, "acme/api"))
	f.openPRs(t, "web", openPR(7, "acme/web"))
	f.turnLeaving(t, "j1", "cmsg_3", "acme/web/w2.txt")
	want := []string{
		"Agent opened a [pull request](https://github.com/acme/api/pull/3)",
		"Agent opened a [pull request](https://github.com/acme/web/pull/7)",
	}
	if got := f.newTexts(t, &told); !slices.Equal(got, want) {
		t.Fatalf("the turn that opened the PRs told %q, want %q", got, want)
	}

	f.reply(t, "j1", "cmsg_4")
	if got := f.newTexts(t, &told); len(got) != 0 {
		t.Errorf("a turn with nothing new told %q, want nothing", got)
	}

	f.restart(t)
	told = 0
	f.turnLeaving(t, "j1", "cmsg_5", "acme/web/w3.txt")
	got := f.newTexts(t, &told)
	if len(got) != 1 || !strings.HasPrefix(got[0], "New commit added: [") ||
		!strings.HasSuffix(got[0], " in acme/web [#7](https://github.com/acme/web/pull/7)") {
		t.Errorf("after a restart the turn told %q, want one New commit added in acme/web linking #7", got)
	}
	for _, text := range got {
		if strings.Contains(text, "Agent opened") {
			t.Errorf("after a restart a PR got its message again: %q", text)
		}
	}
	job := f.job(t, "j1")
	if prs := job.Repos[0].PullRequests; len(prs) != 1 || prs[0].Number != 3 {
		t.Errorf("acme/api is saved with PRs %+v, want #3", prs)
	}
	if prs := job.Repos[1].PullRequests; len(prs) != 1 || prs[0].Number != 7 {
		t.Errorf("acme/web is saved with PRs %+v, want #7", prs)
	}
	if job.PullRequestID != "" && job.PullRequestID != "none" {
		t.Errorf("the job's one-repo PR is %q, want it left alone", job.PullRequestID)
	}
}

func TestSecureModesHowToAllowIsToldOncePerJobFolderJob(t *testing.T) {
	f := newJobFolderFixture(t)
	f.handler.SetSecureMode(true)
	told := 0
	f.start(t, "j1", "cmsg_1")
	branch := f.job(t, "j1").BranchName

	f.turnLeaving(t, "j1", "cmsg_2", "acme/api/a.txt", "acme/web/w.txt")
	want := []string{fmt.Sprintf(repoWorkSavedText, branchInRepo(branch, "acme/api")) + "\n" +
		fmt.Sprintf(repoWorkSavedText, branchInRepo(branch, "acme/web")) + "\n" +
		fmt.Sprintf(secureModeText, secureModeDocsURL)}
	if got := f.newTexts(t, &told); !slices.Equal(got, want) {
		t.Fatalf("the first save told %q, want %q", got, want)
	}

	f.turnLeaving(t, "j1", "cmsg_3", "acme/web/w2.txt")
	if got, want := f.newTexts(t, &told), []string{fmt.Sprintf(repoWorkSavedText, branchInRepo(branch, "acme/web"))}; !slices.Equal(got, want) {
		t.Errorf("the second save told %q, want %q", got, want)
	}
}

func TestFilesOutsideTheReposOfAJobFolderAreToldOnceAndKeepItsFolder(t *testing.T) {
	f := newJobFolderFixture(t)
	told := 0
	f.start(t, "j1", "cmsg_1")
	branch := f.job(t, "j1").BranchName

	f.turnLeaving(t, "j1", "cmsg_2", "acme/web/w.txt", "./notes.md", "scratch/plan.txt", "acme/extra.txt",
		"./<!channel>.md", "./z.txt")
	want := []string{fmt.Sprintf(repoWorkSavedText, branchInRepo(branch, "acme/web")) + "\n" +
		"Files outside the repositories were not saved to GitHub: acme/extra.txt, notes.md, scratch and 2 more. They are still in the agent's folder."}
	if got := f.newTexts(t, &told); !slices.Equal(got, want) {
		t.Fatalf("the turn told %q, want %q", got, want)
	}

	f.turnLeaving(t, "j1", "cmsg_3", "./more.md")
	if got := f.newTexts(t, &told); len(got) != 0 {
		t.Errorf("the next turn told %q, want nothing", got)
	}

	f.restart(t)
	f.turnLeaving(t, "j1", "cmsg_4", "./again.md")
	told = 0
	if got := f.newTexts(t, &told); len(got) != 0 {
		t.Errorf("after a restart the turn told %q, want nothing", got)
	}

	if err := f.handler.appState.RemoveJob("j1"); err != nil {
		t.Fatal(err)
	}
	if err := f.jobFolders.CleanupOrphanedJobFolders(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.folderOf("j1"), "notes.md")); err != nil {
		t.Errorf("the clean-up removed the files outside the repos: %v", err)
	}
}

func TestOnlyRulesFilesAsNairidWroteThemAreNotFilesOutsideTheRepos(t *testing.T) {
	f := newJobFolderFixture(t)
	told := 0
	f.start(t, "j1", "cmsg_1")
	f.reply(t, "j1", "cmsg_2")
	if got := f.newTexts(t, &told); len(got) != 0 {
		t.Fatalf("a turn in a job folder with only nairid's files told %q", got)
	}

	f.turnLeaving(t, "j1", "cmsg_3", "./"+usecases.JobFolderFiles[0])
	want := []string{fmt.Sprintf(outsideFilesText, usecases.JobFolderFiles[0])}
	if got := f.newTexts(t, &told); !slices.Equal(got, want) {
		t.Errorf("a changed rules file told %q, want %q", got, want)
	}
}

func TestAJobFolderJobEndingWithWorkItCannotSaveKeepsItsFolderAndIsToldOnce(t *testing.T) {
	f := newJobFolderFixture(t)
	told := 0
	f.start(t, "j1", "cmsg_1")
	branch := f.job(t, "j1").BranchName
	webRemote := f.remoteOf(t, f.web)
	if err := os.WriteFile(filepath.Join(webRemote, "hooks", "pre-receive"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.turnLeaving(t, "j1", "cmsg_2", "acme/web/w.txt")
	if got, want := f.newTexts(t, &told), []string{fmt.Sprintf(repoCouldNotSaveText, "acme/web", "the push was refused")}; !slices.Equal(got, want) {
		t.Fatalf("the turn told %q, want %q", got, want)
	}

	job := f.job(t, "j1")
	f.handler.saveBeforeJobEnds(context.Background(), *job, false)
	want := []string{fmt.Sprintf(jobEndedUnsavedText, "branch "+branch+" in acme/web")}
	if got := f.newTexts(t, &told); !slices.Equal(got, want) {
		t.Errorf("the job's end told %q, want %q", got, want)
	}
	if err := f.handler.appState.RemoveJob("j1"); err != nil {
		t.Fatal(err)
	}
	if err := f.jobFolders.CleanupOrphanedJobFolders(); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "-C", filepath.Join(f.folderOf("j1"), "acme", "web"), "cat-file", "-e", "HEAD:w.txt").Run(); err != nil {
		t.Errorf("the work that could not be saved is gone: %v", err)
	}
}

func TestAJobFolderJobThatEndsSavesItsWorkFirst(t *testing.T) {
	for name, ends := range map[string]func(f *jobFolderFixture, t *testing.T) []string{
		"when it is idle": func(f *jobFolderFixture, t *testing.T) []string {
			f.handler.saveBeforeJobEnds(context.Background(), *f.job(t, "j1"), false)
			texts, _ := f.sent(t)
			return texts
		},
		"when the agent no longer has one of its repos": func(f *jobFolderFixture, t *testing.T) []string {
			f.handler.jobFolders = f.handler.gitUseCase.NewAgentJobFolders(f.agentRepos(t, "acme/api"),
				func() usecases.ClonesState { return usecases.ClonesReady })
			f.handler.HandleMessage(followUpTo("j1", "cmsg_3"))
			texts, reasons := f.sent(t)
			if len(reasons) != 1 || reasons[0] != jobFolderJobEndsText {
				t.Errorf("the job ended with %q, want %q", reasons, jobFolderJobEndsText)
			}
			return texts
		},
		"when recovery finds its turn too old": func(f *jobFolderFixture, t *testing.T) []string {
			if _, err := f.handler.appState.ChangeJob("j1", func(job *models.JobData) {
				job.UpdatedAt = time.Now().Add(-25 * time.Hour)
			}); err != nil {
				t.Fatal(err)
			}
			f.recover(t)
			texts, _ := f.sent(t)
			if !slices.Contains(texts, "The agent restarted and could not resume this conversation. Please send your message again.") {
				t.Errorf("the thread of the too old job got %q", texts)
			}
			if _, exists := f.handler.appState.GetJobData("j1"); exists {
				t.Error("the too old job is still saved")
			}
			return texts
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newJobFolderFixture(t)
			f.start(t, "j1", "cmsg_1")
			branch := f.job(t, "j1").BranchName
			f.crashDuringFollowUp(t, "j1", "cmsg_2", func() { f.leave(t, "j1", "acme/web", "w.txt") })
			toldBefore := f.restart(t)

			texts := ends(f, t)

			saved := fmt.Sprintf(repoWorkSavedText, branchInRepo(branch, "acme/web"))
			if !slices.Contains(texts, saved) || slices.Contains(toldBefore, saved) {
				t.Errorf("the thread got %q, then %q, want %q once the job ends", toldBefore, texts, saved)
			}
			for _, text := range texts {
				if strings.HasPrefix(text, "Nairi could not save") {
					t.Errorf("the thread got %q", text)
				}
			}
			git := exec.Command("git", "-C", f.remoteOf(t, f.web), "cat-file", "-e", "refs/heads/"+branch+":w.txt")
			if err := git.Run(); err != nil {
				t.Errorf("the work is not on GitHub: %v", err)
			}
		})
	}
}

func TestALookOnlyJobFolderJobCommitsAndPushesNothing(t *testing.T) {
	f := newJobFolderFixture(t)
	pushes := recordGitPushes(t)
	start := startOf("j1", "cmsg_1")
	payload := start.Payload.(models.StartConversationPayload)
	payload.Mode = models.AgentModeAsk
	start.Payload = payload
	f.agent.writeTo = "acme/web"
	if err := f.handler.handleStartConversation(context.Background(), start); err != nil {
		t.Fatal(err)
	}
	f.reply(t, "j1", "cmsg_2")

	web := filepath.Join(f.folderOf("j1"), "acme", "web")
	if pushed := pushes(); len(pushed) != 0 {
		t.Errorf("git pushed %q", pushed)
	}
	if calls := f.ghCalls(); len(calls) != 0 {
		t.Errorf("gh ran %q", calls)
	}
	if status := f.git(web, "status", "--porcelain"); status != "" {
		t.Errorf("acme/web holds %q, want the look-only turn's file set aside", status)
	}
	if subject := f.git(web, "log", "-1", "--format=%s"); subject != "base" {
		t.Errorf("acme/web got the commit %q", subject)
	}
	if refs := f.git(web, "for-each-ref", "--format=%(refname)", "refs/nairid/set-aside/"+usecases.NoJob+"/"); refs == "" {
		t.Error("the look-only turn's file is not set aside")
	}
	if texts, _ := f.sent(t); len(texts) != 0 {
		t.Errorf("the thread got %q", texts)
	}
}

func TestAFilePutIntoARepoFolderBetweenTurnsIsSetAsideAndNeverPushed(t *testing.T) {
	f := newJobFolderFixture(t)
	f.start(t, "j1", "cmsg_1")
	branch := f.job(t, "j1").BranchName
	f.leave(t, "j1", "acme/web", "by-hand.txt")

	f.reply(t, "j1", "cmsg_2")

	web := filepath.Join(f.folderOf("j1"), "acme", "web")
	if status := f.git(web, "status", "--porcelain"); status != "" {
		t.Errorf("acme/web holds %q, want the file set aside", status)
	}
	if remoteBranch(f.remoteOf(t, f.web), branch) != "" {
		t.Error("the file put there by hand was pushed")
	}
	if refs := f.git(web, "for-each-ref", "--format=%(refname)", "refs/nairid/set-aside/"+usecases.NoJob+"/"); refs == "" {
		t.Error("the file put there by hand is not set aside")
	}
	if texts, _ := f.sent(t); len(texts) != 0 {
		t.Errorf("the thread got %q", texts)
	}
}

// A repo folder swapped for a link to another folder is not saved from: its work could be another job's.
func TestTheSafetyNetSavesNothingThroughALinkPlantedInTheJobFolder(t *testing.T) {
	for name, target := range map[string]func(f *jobFolderFixture, t *testing.T) string{
		"a link to the clone":                     func(f *jobFolderFixture, t *testing.T) string { return f.web },
		"a link to another job's repo":            func(f *jobFolderFixture, t *testing.T) string { return filepath.Join(f.folderOf("j2"), "acme", "web") },
		"an owner folder linked to another job's": nil,
	} {
		t.Run(name, func(t *testing.T) {
			f := newJobFolderFixture(t)
			pushes := recordGitPushes(t)
			f.start(t, "j1", "cmsg_1")
			f.start(t, "j2", "cmsg_9")
			job := f.job(t, "j1")
			f.leave(t, "j2", "acme/web", "other-job.txt")
			if err := os.WriteFile(filepath.Join(f.web, "in-clone.txt"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			if target == nil {
				owner := filepath.Join(f.folderOf("j1"), "acme")
				if err := os.Rename(owner, owner+"-moved"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(f.folderOf("j2"), "acme"), owner); err != nil {
					t.Fatal(err)
				}
			} else {
				web := filepath.Join(f.folderOf("j1"), "acme", "web")
				if err := os.Rename(web, web+"-moved"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target(f, t), web); err != nil {
					t.Fatal(err)
				}
			}
			told, _ := f.sent(t)

			f.handler.saveUnfinishedWork(*job)

			if pushed := pushes(); len(pushed) != 0 {
				t.Errorf("git pushed %q", pushed)
			}
			texts, _ := f.sent(t)
			want := fmt.Sprintf(repoCouldNotSaveText, "acme/web", errRepoFolderChanged.Error())
			if got := texts[len(told):]; !slices.Contains(got, want) && !slices.ContainsFunc(got, func(text string) bool {
				return strings.Contains(text, want)
			}) {
				t.Errorf("the thread got %q, want %q", got, want)
			}
			if stored := f.job(t, "j1"); !stored.UnsavedWork {
				t.Error("the job is saved as having all its work on GitHub")
			}
		})
	}
}

func TestATurnStoppedBeforeItsSessionInAJobFolderSavesItsWork(t *testing.T) {
	f := newJobFolderFixture(t)
	f.agent.session = ""
	stopped, stop := context.WithCancel(context.Background())
	f.agent.duringRun = func(workDir string) {
		f.leave(t, "j1", "acme/web", "half.txt")
		stop()
	}

	err := f.handler.handleStartConversation(stopped, startOf("j1", "cmsg_1"))
	if _, ok := core.IsTurnStopped(err); !ok {
		t.Fatalf("start returned %v, want the turn stopped", err)
	}

	job := f.job(t, "j1")
	git := exec.Command("git", "-C", f.remoteOf(t, f.web), "log", "-1", "--format=%s", job.BranchName)
	subject, err := git.Output()
	if err != nil || strings.TrimSpace(string(subject)) != usecases.StoppedWorkCommitMessage {
		t.Errorf("the remote's %s holds %q (%v), want the stopped turn's commit", job.BranchName, subject, err)
	}
	if texts, _ := f.sent(t); !slices.Contains(texts, fmt.Sprintf(repoWorkSavedText, branchInRepo(job.BranchName, "acme/web"))) {
		t.Errorf("the thread got %q", texts)
	}
	if job.ClaudeSessionID != "" || len(job.Repos) != 2 || job.WorktreePath != f.folderOf("j1") {
		t.Errorf("the stopped job is saved with session %q, repos %+v and folder %q", job.ClaudeSessionID, job.Repos, job.WorktreePath)
	}
}

// The default branch of acme/web cannot be checked first, as its push goes to another URL than the one asked,
// and on GitHub it is the job's own branch: nothing is pushed to it, and the thread is told the work could not
// be saved. acme/api is saved.
func TestAJobFolderRepoWhoseDefaultIsTheJobsOwnBranchIsNotPushedTo(t *testing.T) {
	f := newJobFolderFixture(t)
	told := 0
	f.start(t, "j1", "cmsg_1")
	branch := f.job(t, "j1").BranchName
	web := f.remoteOf(t, f.web)
	f.git(web, "branch", branch, "main")
	f.git(web, "symbolic-ref", "HEAD", "refs/heads/"+branch)
	before := f.git(web, "rev-parse", branch)
	f.git(f.web, "config", "remote.origin.pushurl", "file://"+web)
	f.newTexts(t, &told)

	f.turnLeaving(t, "j1", "cmsg_2", "acme/api/a.txt", "acme/web/w.txt")

	if after := f.git(web, "rev-parse", branch); after != before {
		t.Errorf("the default branch %s of acme/web moved from %.7s to %.7s", branch, before, after)
	}
	want := []string{fmt.Sprintf(repoWorkSavedText, branchInRepo(branch, "acme/api")) + "\n" +
		fmt.Sprintf(repoCouldNotSaveText, "acme/web", "the push was refused")}
	if got := f.newTexts(t, &told); !slices.Equal(got, want) {
		t.Errorf("the turn told %q, want %q", got, want)
	}
	f.git(filepath.Join(f.folderOf("j1"), "acme", "web"), "cat-file", "-e", "HEAD:w.txt")
}

// hangPushesIn makes every git push from a folder named folder wait for wait before it runs.
func hangPushesIn(t *testing.T, folder string, wait time.Duration) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\ncase \" $* \" in *\" push \"*) [ \"$(basename \"$(pwd -P)\")\" = %s ] && sleep %d ;; esac\nexec '%s' \"$@\"\n",
		folder, int(wait.Seconds()), realGit)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A push that hangs in one repo is stopped after PushTimeout: the other repos are saved and told in the same
// message, no later than that, and the hanging repo is told its work could not be saved.
func TestAPushThatHangsInOneRepoHoldsTheOthersNoLongerThanPushTimeout(t *testing.T) {
	defer func(timeout time.Duration) { clients.PushTimeout = timeout }(clients.PushTimeout)
	clients.PushTimeout = 2 * time.Second
	f := newJobFolderFixtureOf(t, "acme/api", "acme/web", "beta/site")
	told := 0
	f.start(t, "j1", "cmsg_1")
	branch := f.job(t, "j1").BranchName
	f.newTexts(t, &told)
	hangPushesIn(t, "web", 20*time.Second)

	start := time.Now()
	f.turnLeaving(t, "j1", "cmsg_2", "acme/api/a.txt", "acme/web/w.txt", "beta/site/s.txt")

	if took := time.Since(start); took > 15*time.Second {
		t.Errorf("the turn ended after %s, want within the 2s push limit and the other repos' saves", took)
	}
	want := []string{fmt.Sprintf(repoWorkSavedText, branchInRepo(branch, "acme/api")) + "\n" +
		fmt.Sprintf(repoWorkSavedText, branchInRepo(branch, "beta/site")) + "\n" +
		fmt.Sprintf(repoCouldNotSaveText, "acme/web", "the push was refused")}
	if got := f.newTexts(t, &told); !slices.Equal(got, want) {
		t.Errorf("the turn told %q, want %q", got, want)
	}
	if remoteBranch(f.remoteOf(t, f.clones["acme/web"]), branch) != "" {
		t.Error("the push that hung moved acme/web's remote")
	}
	f.git(filepath.Join(f.folderOf("j1"), "acme", "web"), "cat-file", "-e", "HEAD:w.txt")
}

// The safety reviewer's nine cases: a git repository inside a repo folder, made there by the agent or a worktree
// it added there. The repo's save takes only a gitlink to GitHub, not that repository's commits or files, so the
// thread names it once, with the files outside the repositories, and its job folder stays after the job ends.
func TestARepositoryInsideARepoFolderIsToldOnceAndKeepsItsJobFolder(t *testing.T) {
	states := map[string]func(t *testing.T, f *jobFolderFixture, web string) (name string, kept []string){
		"a repository with a commit and nothing else": func(t *testing.T, f *jobFolderFixture, web string) (string, []string) {
			f.git(web, "init", "-q", "nested")
			f.leave(t, "j1", "acme/web/nested", "n.txt")
			f.git(filepath.Join(web, "nested"), "add", "-A")
			f.git(filepath.Join(web, "nested"), "commit", "-q", "-m", "nested")
			return "nested", []string{filepath.Join(web, "nested", "n.txt")}
		},
		"a repository with a commit and a file not committed": func(t *testing.T, f *jobFolderFixture, web string) (string, []string) {
			f.git(web, "init", "-q", "nested")
			f.leave(t, "j1", "acme/web/nested", "n.txt")
			f.git(filepath.Join(web, "nested"), "add", "-A")
			f.git(filepath.Join(web, "nested"), "commit", "-q", "-m", "nested")
			f.leave(t, "j1", "acme/web/nested", "n2.txt")
			return "nested", []string{filepath.Join(web, "nested", "n.txt"), filepath.Join(web, "nested", "n2.txt")}
		},
		"a worktree added inside with a file not committed": func(t *testing.T, f *jobFolderFixture, web string) (string, []string) {
			f.git(web, "worktree", "add", "-q", "-b", "agent-wt", "wt")
			f.leave(t, "j1", "acme/web", "i.txt")
			f.git(web, "add", "i.txt")
			f.git(web, "commit", "-q", "-m", "agent")
			f.leave(t, "j1", "acme/web/wt", "w.txt")
			return "wt", []string{filepath.Join(web, "wt", "w.txt")}
		},
	}
	for state, leave := range states {
		for _, path := range []string{"end of turn", "restart recovery", "job end idle and clean-up"} {
			t.Run(state+", "+path, func(t *testing.T) {
				f := newJobFolderFixture(t)
				told := 0
				f.start(t, "j1", "cmsg_1")
				branch := f.job(t, "j1").BranchName
				f.newTexts(t, &told)
				web := filepath.Join(f.folderOf("j1"), "acme", "web")
				var name string
				var kept []string
				leaveIt := func() { name, kept = leave(t, f, web) }

				if path == "restart recovery" {
					f.crashDuringFollowUp(t, "j1", "cmsg_2", leaveIt)
					f.restart(t)
					told = 0
					f.recover(t)
				} else {
					f.agent.duringRun = func(string) { leaveIt() }
					f.reply(t, "j1", "cmsg_2")
					f.agent.duringRun = nil
				}
				texts := f.newTexts(t, &told)
				line := fmt.Sprintf(outsideFilesText, "acme/web/"+name)
				if path != "restart recovery" {
					want := []string{fmt.Sprintf(repoWorkSavedText, branchInRepo(branch, "acme/web")) + "\n" + line}
					if !slices.Equal(texts, want) {
						t.Errorf("the turn told %q, want %q", texts, want)
					}
				} else if strings.Count(strings.Join(texts, "\n"), line) != 1 {
					t.Errorf("the thread got %q, want %q once", texts, line)
				}

				if path == "job end idle and clean-up" {
					f.handler.saveBeforeJobEnds(context.Background(), *f.job(t, "j1"), false)
					if err := f.handler.appState.RemoveJob("j1"); err != nil {
						t.Fatal(err)
					}
					if err := f.jobFolders.CleanupOrphanedJobFolders(); err != nil {
						t.Fatal(err)
					}
				} else {
					f.reply(t, "j1", "cmsg_3")
				}
				if again := f.newTexts(t, &told); len(again) != 0 {
					t.Errorf("after that the thread got %q, want nothing", again)
				}
				for _, file := range kept {
					if _, err := os.Stat(file); err != nil {
						t.Errorf("%s is gone: %v", file, err)
					}
				}
			})
		}
	}
}

// A job laid out in a job folder ends with work in acme/web that cannot reach GitHub. Where its repo folder is
// still there, the thread is told the work is still in the agent's folder, and the clean-up keeps the folder with
// the work in it. Where the agent removed the repo folder itself, the thread is told what is left stays on the
// agent: its commit, on the branch, in the agent's clone.
func TestAJobFolderJobEndingWithWorkNotOnGitHubLeavesItWhereTheThreadIsTold(t *testing.T) {
	for name, tc := range map[string]struct {
		leave      func(t *testing.T, f *jobFolderFixture, web string)
		folderGone bool
		file       string // committed on the branch the thread names, or left in the folder
	}{
		"a file not committed": {leave: func(t *testing.T, f *jobFolderFixture, web string) {
			f.leave(t, "j1", "acme/web", "u.txt")
		}, file: "u.txt"},
		"a commit of the agent": {leave: func(t *testing.T, f *jobFolderFixture, web string) {
			f.leave(t, "j1", "acme/web", "c.txt")
			f.git(web, "add", "c.txt")
			f.git(web, "commit", "-q", "-m", "agent")
		}, file: "c.txt"},
		"a commit on main": {leave: func(t *testing.T, f *jobFolderFixture, web string) {
			f.git(web, "switch", "-q", "--ignore-other-worktrees", "main")
			f.leave(t, "j1", "acme/web", "m.txt")
			f.git(web, "add", "m.txt")
			f.git(web, "commit", "-q", "-m", "agent on main")
		}, file: "m.txt"},
		"the repo folder removed by the agent after a commit": {leave: func(t *testing.T, f *jobFolderFixture, web string) {
			f.leave(t, "j1", "acme/web", "d.txt")
			f.git(web, "add", "d.txt")
			f.git(web, "commit", "-q", "-m", "agent")
			if err := os.RemoveAll(web); err != nil {
				t.Fatal(err)
			}
		}, folderGone: true, file: "d.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newJobFolderFixture(t)
			if err := os.WriteFile(filepath.Join(f.remoteOf(t, f.web), "hooks", "pre-receive"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			told := 0
			f.start(t, "j1", "cmsg_1")
			web := filepath.Join(f.folderOf("j1"), "acme", "web")
			f.agent.duringRun = func(string) { tc.leave(t, f, web) }
			f.reply(t, "j1", "cmsg_2")
			f.agent.duringRun = nil
			f.newTexts(t, &told)

			job := f.job(t, "j1")
			f.handler.saveBeforeJobEnds(context.Background(), *job, false)
			branch := f.job(t, "j1").Repos[1].BranchName
			text, at := jobEndedUnsavedText, "the folder"
			if tc.folderGone {
				text, at = jobEndedFolderGoneText, "the clone"
			}
			want := []string{fmt.Sprintf(text, "branch "+branch+" in acme/web")}
			if got := f.newTexts(t, &told); !slices.Equal(got, want) {
				t.Errorf("the job's end told %q, want %q", got, want)
			}
			if err := f.handler.appState.RemoveJob("j1"); err != nil {
				t.Fatal(err)
			}
			if err := f.jobFolders.CleanupOrphanedJobFolders(); err != nil {
				t.Fatal(err)
			}

			if tc.folderGone {
				f.git(f.web, "cat-file", "-e", branch+":"+tc.file)
				return
			}
			if _, err := os.Stat(filepath.Join(web, tc.file)); err != nil {
				t.Errorf("%s is not in %s after the clean-up: %v", tc.file, at, err)
			}
			if current := f.git(web, "branch", "--show-current"); current != branch {
				t.Errorf("acme/web is on %q, want the branch the thread names, %q", current, branch)
			}
		})
	}
}

// refusePushes makes the remote of clone refuse every push, or take them again.
func (f *jobFolderFixture) refusePushes(t *testing.T, clone string, refuse bool) {
	t.Helper()
	hook := filepath.Join(f.remoteOf(t, clone), "hooks", "pre-receive")
	if !refuse {
		if err := os.Remove(hook); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// requireSetAsideNotPushed fails unless the file name put into folder of job j1 by hand is set aside under
// nairid's refs for no job and is on no branch of the remote.
func (f *jobFolderFixture) requireSetAsideNotPushed(t *testing.T, clone, folder, name string) {
	t.Helper()
	dir := filepath.Join(f.folderOf("j1"), folder)
	if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
		t.Errorf("%s is still in %s, want it set aside", name, folder)
	}
	refs := f.git(dir, "for-each-ref", "--format=%(refname)", "refs/nairid/set-aside/"+usecases.NoJob+"/")
	if refs == "" || exec.Command("git", "-C", dir, "cat-file", "-e", strings.Fields(refs)[0]+":"+name).Run() != nil {
		t.Errorf("%s is not set aside: refs %q", name, refs)
	}
	remote := f.remoteOf(t, clone)
	for _, branch := range strings.Fields(f.git(remote, "for-each-ref", "--format=%(refname:short)", "refs/heads")) {
		if exec.Command("git", "-C", remote, "cat-file", "-e", branch+":"+name).Run() == nil {
			t.Errorf("%s, put there by hand, was pushed to %s", name, branch)
		}
	}
}

// Safety review M1: acme/web's push was refused after all the turn's files were committed. A file put there by
// hand before the next turn is not the job's: it is set aside and never pushed, while the job's commit is.
func TestAFilePutByHandAfterAFailedPushIsSetAsideNotSavedAsTheJobs(t *testing.T) {
	f := newJobFolderFixture(t)
	f.start(t, "j1", "cmsg_1")
	branch := f.job(t, "j1").BranchName
	f.refusePushes(t, f.web, true)
	f.turnLeaving(t, "j1", "cmsg_2", "acme/web/w.txt")
	f.refusePushes(t, f.web, false)
	f.leave(t, "j1", "acme/web", "by-hand.txt")

	f.reply(t, "j1", "cmsg_3")

	f.requireSetAsideNotPushed(t, f.web, "acme/web", "by-hand.txt")
	f.git(f.remoteOf(t, f.web), "cat-file", "-e", branch+":w.txt")
}

// Safety review M7: acme/api was saved and acme/web was not. A file put into acme/api by hand before the next
// turn is not the job's, though the job still has work to save elsewhere: it is set aside and never pushed.
func TestAFilePutByHandIntoASavedRepoWhileAnotherFailedIsSetAside(t *testing.T) {
	f := newJobFolderFixture(t)
	f.start(t, "j1", "cmsg_1")
	f.refusePushes(t, f.web, true)
	f.turnLeaving(t, "j1", "cmsg_2", "acme/api/a.txt", "acme/web/w.txt")
	if job := f.job(t, "j1"); !job.UnsavedWork || !job.Repos[0].WorkOnGitHub {
		t.Fatalf("after the turn the job is saved as %+v, want acme/api saved and work left in acme/web", job.Repos)
	}
	f.leave(t, "j1", "acme/api", "by-hand.txt")

	f.reply(t, "j1", "cmsg_3")

	f.requireSetAsideNotPushed(t, f.api, "acme/api", "by-hand.txt")
}

// Safety review M2: GitHub answers with a PR a person opened before the job began. It is no PR the agent opened:
// no "Agent opened" message, and the new commit links it.
func TestAPROpenedBeforeTheJobBeganGetsNoAgentOpenedMessage(t *testing.T) {
	f := newJobFolderFixture(t)
	told := 0
	f.start(t, "j1", "cmsg_1")
	f.newTexts(t, &told)
	url := "https://github.com/acme/web/pull/4"
	f.openPRs(t, "web", fmt.Sprintf(`[{"number":4,"url":%q,"createdAt":%q,"isCrossRepository":false}]`,
		url, time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)))

	f.turnLeaving(t, "j1", "cmsg_2", "acme/web/w.txt")

	got := f.newTexts(t, &told)
	if len(got) != 1 || !strings.HasPrefix(got[0], "New commit added: [") || !strings.HasSuffix(got[0], " in acme/web [#4]("+url+")") {
		t.Errorf("the turn told %q, want one New commit added in acme/web linking #4", got)
	}
	if prs := f.job(t, "j1").Repos[1].PullRequests; len(prs) != 1 || prs[0].Number != 4 {
		t.Errorf("acme/web is saved with PRs %+v, want #4", prs)
	}
}

// Safety review M3: before the job ends only acme/web, the repo whose work was not on GitHub, is saved again. What
// that save did is stored for acme/web, and acme/api stays as it was.
func TestTheSaveBeforeAJobEndsStoresItsResultForTheRepoItSaved(t *testing.T) {
	f := newJobFolderFixture(t)
	f.start(t, "j1", "cmsg_1")
	branch := f.job(t, "j1").BranchName
	f.refusePushes(t, f.web, true)
	f.turnLeaving(t, "j1", "cmsg_2", "acme/api/a.txt", "acme/web/w.txt")
	before := f.job(t, "j1").Repos[0]
	f.refusePushes(t, f.web, false)

	f.handler.saveBeforeJobEnds(context.Background(), *f.job(t, "j1"), false)

	job := f.job(t, "j1")
	if job.UnsavedWork || !job.Repos[1].WorkOnGitHub || job.Repos[1].FilesPutAway {
		t.Errorf("after acme/web was saved the job is stored with unsaved work %v and repos %+v", job.UnsavedWork, job.Repos)
	}
	if !reflect.DeepEqual(job.Repos[0], before) {
		t.Errorf("acme/api is stored as %+v, want it as it was, %+v", job.Repos[0], before)
	}
	f.git(f.remoteOf(t, f.web), "cat-file", "-e", branch+":w.txt")
}

// Safety review M4: acme/web's work went to a branch of its own, as the agent had left it on main. While acme/web's
// default branch cannot be checked first, its next save still goes to that branch, not to yet another one.
func TestARepoOnABranchOfItsOwnIsSavedToThatBranch(t *testing.T) {
	f := newJobFolderFixture(t)
	told := 0
	f.start(t, "j1", "cmsg_1")
	jobBranch := f.job(t, "j1").BranchName
	web := filepath.Join(f.folderOf("j1"), "acme", "web")
	f.agent.duringRun = func(string) {
		f.git(web, "switch", "-q", "--ignore-other-worktrees", "main")
		f.leave(t, "j1", "acme/web", "on-main.txt")
	}
	f.reply(t, "j1", "cmsg_2")
	f.agent.duringRun = nil
	own := f.job(t, "j1").Repos[1].BranchName
	if own == jobBranch || !strings.HasPrefix(own, "nairid/") {
		t.Fatalf("acme/web's work went to %q, want a new branch of the job", own)
	}
	f.newTexts(t, &told)
	f.git(f.web, "config", "remote.origin.pushurl", "file://"+f.remoteOf(t, f.web))

	f.turnLeaving(t, "j1", "cmsg_3", "acme/web/next.txt")

	if want := []string{fmt.Sprintf(repoWorkSavedText, branchInRepo(own, "acme/web"))}; !slices.Equal(f.newTexts(t, &told), want) {
		t.Errorf("the turn did not tell %q", want)
	}
	if got := f.job(t, "j1").Repos[1].BranchName; got != own {
		t.Errorf("acme/web is stored on %q, want %q", got, own)
	}
	f.git(f.remoteOf(t, f.web), "cat-file", "-e", own+":next.txt")
}

// Safety review M8: a look-only job whose repo folder was swapped for a link to another job's repo folder sets
// nothing aside through it: the other job's file stays where it is.
func TestALookOnlyJobSetsNothingAsideThroughALinkPlantedInItsJobFolder(t *testing.T) {
	f := newJobFolderFixture(t)
	start := startOf("j1", "cmsg_1")
	payload := start.Payload.(models.StartConversationPayload)
	payload.Mode = models.AgentModeAsk
	start.Payload = payload
	if err := f.handler.handleStartConversation(context.Background(), start); err != nil {
		t.Fatal(err)
	}
	f.start(t, "j2", "cmsg_9")
	f.leave(t, "j2", "acme/web", "other-job.txt")
	web := filepath.Join(f.folderOf("j1"), "acme", "web")
	if err := os.Rename(web, web+"-moved"); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(f.folderOf("j2"), "acme", "web")
	if err := os.Symlink(other, web); err != nil {
		t.Fatal(err)
	}

	f.reply(t, "j1", "cmsg_2")

	if _, err := os.Stat(filepath.Join(other, "other-job.txt")); err != nil {
		t.Errorf("the other job's file is gone: %v", err)
	}
	if refs := f.git(other, "for-each-ref", "--format=%(refname)", "refs/nairid/set-aside/"); refs != "" {
		t.Errorf("something was set aside through the link: %q", refs)
	}
}
