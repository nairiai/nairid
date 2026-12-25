package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gammazero/workerpool"

	"nairid/core"
	"nairid/internal/testsupport"
	"nairid/models"
	"nairid/usecases"
)

// recordGitPushes puts a git first on PATH that writes down the arguments of each git push, and only those, then
// runs the real git.
func recordGitPushes(t *testing.T) (pushes func() []string) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "pushes")
	script := "#!/bin/sh\nfor arg in \"$@\"; do if [ \"$arg\" = push ]; then echo \"$*\" >> '" + log + "'; break; fi; done\n" +
		"exec '" + realGit + "' \"$@\"\n"
	testsupport.WriteScript(t, filepath.Join(dir, "git"), script)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() []string {
		written, _ := os.ReadFile(log)
		if len(written) == 0 {
			return nil
		}
		return strings.Split(strings.TrimSuffix(string(written), "\n"), "\n")
	}
}

// restart is nairid starting again: a new handler reads the jobs back from the state file's JSON and recovers
// them. It gives what the old handler's thread got.
func (f *jobFolderFixture) restart(t *testing.T) []string {
	t.Helper()
	toldBefore, _ := f.sent(t)
	jobs := map[string]*models.JobData{}
	for id, job := range f.handler.appState.GetAllJobs() {
		raw, err := json.Marshal(job)
		if err != nil {
			t.Fatal(err)
		}
		var back models.JobData
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		jobs[id] = &back
	}
	f.newHandler(t)
	if err := f.handler.appState.Restore(jobs, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	return toldBefore
}

// recover runs recovery after a restart and waits until every recovered turn, with its safety net, is over.
func (f *jobFolderFixture) recover(t *testing.T) {
	t.Helper()
	pool := workerpool.New(1)
	dispatcher := NewJobDispatcher(f.handler, pool, f.handler.appState)
	f.handler.SetJobEvictor(dispatcher)
	RecoverJobs(f.handler.appState, f.handler.gitUseCase, dispatcher, f.handler)
	pool.StopWait()
	waitForRecoveryPosts()
}

// waitForRecoveryPosts gives what recovery posts the time to reach the queue: it queues them from goroutines of
// their own, which a flush of the queue does not wait for.
func waitForRecoveryPosts() {
	time.Sleep(300 * time.Millisecond)
}

// crashDuringFollowUp runs a follow-up whose run leaves work and then never comes back, as when nairid dies
// mid-turn: nothing after the run happens.
func (f *jobFolderFixture) crashDuringFollowUp(t *testing.T, jobID, processedMessageID string, leaveWork func()) {
	t.Helper()
	done := make(chan struct{})
	f.agent.duringRun = func(string) {
		leaveWork()
		runtime.Goexit()
	}
	go func() {
		defer close(done)
		_ = f.handler.handleUserMessage(context.Background(), followUpTo(jobID, processedMessageID))
	}()
	<-done
	f.agent.duringRun = nil
}

const workFile = "safety-net.txt"

type turnEnd string

const (
	endOfTurn       turnEnd = "end of turn"
	stoppedTurn     turnEnd = "Stop"
	timedOutTurn    turnEnd = "timeout"
	failedTurn      turnEnd = "failure"
	restartRecovery turnEnd = "restart recovery"
)

type remoteCase string

const (
	pushWorks        remoteCase = "push works"
	pushRefused      remoteCase = "push refused in one repo"
	defaultUnknown   remoteCase = "default branch unknown in one repo"
	theOddRepoNumber            = 1 // the repo that is refused, or whose default branch is unknown, and the one with work in "one"
)

var fiveRepos = []string{"acme/api", "acme/web", "acme/docs", "beta/site", "beta/app"}

// The safety net at every end of a turn of a job folder job, in real git with local bare remotes: where every
// byte ends up, what the thread gets, how many gh lookups and git pushes run, and that no default branch moves.
func TestTheSafetyNetSavesEveryRepoOfAJobFolderJobOnEveryEndOfATurn(t *testing.T) {
	for _, repoCount := range []int{2, 5} {
		for _, unsaved := range []string{"none", "one", "all"} {
			for _, end := range []turnEnd{endOfTurn, stoppedTurn, timedOutTurn, failedTurn, restartRecovery} {
				for _, remote := range []remoteCase{pushWorks, pushRefused, defaultUnknown} {
					if unsaved == "none" && remote != pushWorks {
						continue // nothing to push, so the remote does not matter
					}
					name := fmt.Sprintf("%d repos, unsaved in %s, %s, %s", repoCount, unsaved, end, remote)
					t.Run(name, func(t *testing.T) {
						runSafetyNetCase(t, fiveRepos[:repoCount], unsaved, end, remote)
					})
				}
			}
		}
	}
}

func runSafetyNetCase(t *testing.T, names []string, unsaved string, end turnEnd, remote remoteCase) {
	f := newJobFolderFixtureOf(t, names...)
	pushes := recordGitPushes(t)
	remotes := map[string]string{}
	mainBefore := map[string]string{}
	for _, name := range names {
		remotes[name] = f.remoteOf(t, f.clones[name])
		mainBefore[name] = remoteBranch(remotes[name], "main")
	}
	odd := names[theOddRepoNumber]
	switch remote {
	case pushRefused:
		hook := filepath.Join(remotes[odd], "hooks", "pre-receive")
		testsupport.WriteScript(t, hook, "#!/bin/sh\nexit 1\n")
	case defaultUnknown:
		// A push that does not go to the one URL that is asked: nairid cannot check the default branch.
		f.git(f.clones[odd], "config", "remote.origin.pushurl", "file://"+remotes[odd])
	}
	var withWork []string
	switch unsaved {
	case "one":
		withWork = []string{odd}
	case "all":
		withWork = names
	}

	f.start(t, "j1", "cmsg_1")
	job := f.job(t, "j1")
	branch := job.BranchName
	leaveWork := func() {
		for _, name := range withWork {
			if err := os.WriteFile(filepath.Join(job.WorktreePath, name, workFile), []byte(name+"\n"), 0o644); err != nil {
				t.Error(err)
			}
		}
	}
	pushesBefore, ghBefore := len(pushes()), len(f.ghCalls())
	toldBefore, _ := f.sent(t)

	var thread []string
	switch end {
	case endOfTurn, stoppedTurn, timedOutTurn, failedTurn:
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		f.agent.duringRun = func(string) {
			leaveWork()
			if end == stoppedTurn {
				stop()
			}
		}
		switch end {
		case timedOutTurn:
			f.agent.runErr = &core.ErrSessionTimeout{Timeout: time.Minute, SessionID: "session-1", Err: errors.New("killed")}
		case failedTurn:
			f.agent.runErr = errors.New("the CLI exited with status 1")
		}
		err := f.handler.handleUserMessage(ctx, followUpTo("j1", "cmsg_2"))
		if (err == nil) != (end == endOfTurn) {
			t.Fatalf("the follow-up returned %v", err)
		}
		thread, _ = f.sent(t)
		thread = thread[len(toldBefore):]
	case restartRecovery:
		f.crashDuringFollowUp(t, "j1", "cmsg_2", leaveWork)
		thread = f.restart(t)[len(toldBefore):]
		if len(thread) != 0 {
			t.Fatalf("the turn that died told the thread %q", thread)
		}
		f.recover(t)
		thread, _ = f.sent(t)
	}

	refused := func(name string) bool { return remote == pushRefused && name == odd }
	var savedLines, failedLines []string
	wantLookups, wantPushes := 0, 0
	for _, name := range withWork {
		wantPushes++
		if refused(name) {
			failedLines = append(failedLines, fmt.Sprintf(repoCouldNotSaveText, name, "the push was refused"))
			if end == restartRecovery {
				wantPushes++ // again at the end of the recovered turn
			}
			continue
		}
		savedLines = append(savedLines, fmt.Sprintf(repoWorkSavedText, branchInRepo(branch, name)))
		wantLookups++
		if end == restartRecovery {
			wantLookups += 2 // the recovered save, the PRs of its branch before the recovered turn, then the end of that turn
		}
	}
	var want []string
	if end == restartRecovery {
		// The save before the recovered turn tells no failure; the safety net at its end does.
		if len(savedLines) > 0 {
			want = append(want, strings.Join(savedLines, "\n"))
		}
		if len(failedLines) > 0 {
			want = append(want, strings.Join(failedLines, "\n"))
		}
	} else if lines := append(slices.Clone(savedLines), failedLines...); len(lines) > 0 {
		want = append(want, strings.Join(lines, "\n"))
	}
	if strings.Join(thread, "\n---\n") != strings.Join(want, "\n---\n") {
		t.Errorf("the thread got\n%s\nwant\n%s", strings.Join(thread, "\n---\n"), strings.Join(want, "\n---\n"))
	}

	newPushes := pushes()[pushesBefore:]
	if len(newPushes) != wantPushes {
		t.Errorf("git push ran %d times, want %d: %q", len(newPushes), wantPushes, newPushes)
	}
	for _, push := range newPushes {
		if !strings.HasSuffix(push, "refs/heads/"+branch+":refs/heads/"+branch) {
			t.Errorf("a push named %q, want only the job's branch", push)
		}
	}
	lookups := f.ghCalls()[ghBefore:]
	if len(lookups) != wantLookups {
		t.Errorf("gh ran %d times, want %d: %q", len(lookups), wantLookups, lookups)
	}
	for _, lookup := range lookups {
		repo, _, _ := strings.Cut(lookup, " ")
		if !strings.Contains(lookup, " pr list --head="+branch+" ") ||
			!slices.ContainsFunc(withWork, func(name string) bool { return filepath.Base(name) == repo && !refused(name) }) {
			t.Errorf("gh ran %q, want PR lookups of the job's branch only in a repo whose work went to GitHub", lookup)
		}
	}

	for _, name := range names {
		if got := remoteBranch(remotes[name], "main"); got != mainBefore[name] {
			t.Errorf("the default branch of %s moved from %.7s to %.7s", name, mainBefore[name], got)
		}
		folder := filepath.Join(job.WorktreePath, name)
		if status := f.git(folder, "status", "--porcelain"); status != "" {
			t.Errorf("%s holds files that are not committed: %q", name, status)
		}
		hasWork := slices.Contains(withWork, name)
		onGitHub := exec.Command("git", "-C", remotes[name], "cat-file", "-e", "refs/heads/"+branch+":"+workFile).Run() == nil
		inFolder := exec.Command("git", "-C", folder, "cat-file", "-e", "HEAD:"+workFile).Run() == nil
		switch {
		case !hasWork && (onGitHub || inFolder):
			t.Errorf("%s got a file the turn did not leave there", name)
		case hasWork && refused(name) && (onGitHub || !inFolder):
			t.Errorf("the work in %s is on GitHub: %v, committed in its folder: %v; want it committed in its folder only", name, onGitHub, inFolder)
		case hasWork && !refused(name) && !onGitHub:
			t.Errorf("the work in %s is not on GitHub", name)
		}
		if !hasWork && remoteBranch(remotes[name], branch) != "" {
			t.Errorf("%s got the job's branch, want no push from a repo the turn did not change", name)
		}
	}

	stored := f.job(t, "j1")
	wantUnsaved := remote == pushRefused && slices.Contains(withWork, odd)
	if stored.UnsavedWork != wantUnsaved {
		t.Errorf("the job is saved with unsaved work %v, want %v", stored.UnsavedWork, wantUnsaved)
	}
	for _, repo := range stored.Repos {
		if repo.BranchName != branch {
			t.Errorf("%s is saved on branch %q, want the job's %q", repo.Repo, repo.BranchName, branch)
		}
		if wantOnGitHub := remote != pushRefused || repo.Repo != odd || !slices.Contains(withWork, odd); repo.WorkOnGitHub != wantOnGitHub {
			t.Errorf("%s is saved with its work on GitHub %v, want %v", repo.Repo, repo.WorkOnGitHub, wantOnGitHub)
		}
	}
	if end == stoppedTurn || end == timedOutTurn || end == failedTurn {
		for _, name := range withWork {
			if subject := f.git(filepath.Join(job.WorktreePath, name), "log", "-1", "--format=%s"); subject != usecases.StoppedWorkCommitMessage {
				t.Errorf("the work in %s was committed as %q, want %q", name, subject, usecases.StoppedWorkCommitMessage)
			}
		}
	}
}
