package handlers

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gammazero/workerpool"

	"nairid/clients"
	"nairid/models"
)

// olderVersionRow is a job as 0.0.142 and 0.0.143 save it: none of this version's keys.
func olderVersionRow(job *models.JobData, status models.JobStatus, processedMessageID string, updatedAt time.Time) map[string]any {
	row := map[string]any{
		"job_id": job.JobID, "branch_name": job.BranchName, "claude_session_id": job.ClaudeSessionID,
		"processed_message_id": processedMessageID, "message_link": job.MessageLink, "status": status, "mode": job.Mode,
		"updated_at": updatedAt,
	}
	if job.WorktreePath != "" {
		row["worktree_path"] = job.WorktreePath
	}
	return row
}

// restoreAsOlderVersion loads the rows as this version does when it starts after the update.
func restoreAsOlderVersion(t *testing.T, r *safetyNetRepo, rows ...map[string]any) {
	t.Helper()
	jobs := map[string]map[string]any{}
	for _, row := range rows {
		jobs[row["job_id"].(string)] = row
	}
	raw, err := json.Marshal(map[string]any{"agent_id": "agent", "jobs": jobs, "queued_messages": map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := models.LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.handler.appState.Restore(loaded.Jobs, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
}

// recoverAtStart runs what a start runs, and waits for the turns it started.
func recoverAtStart(t *testing.T, r *safetyNetRepo) time.Duration {
	t.Helper()
	pool := workerpool.New(1)
	dispatcher := NewJobDispatcher(r.handler, pool, r.handler.appState)
	r.handler.SetJobEvictor(dispatcher)
	began := time.Now()
	RecoverJobs(r.handler.appState, r.handler.gitUseCase, dispatcher, r.handler)
	took := time.Since(began)
	pool.StopWait()
	waitForRecoveryPosts()
	return took
}

// keptLocally says whether a branch or one of nairid's own refs in the agent's clone holds file.
func keptLocally(r *safetyNetRepo, file string) bool {
	for _, ref := range strings.Fields(r.git(r.repo, "for-each-ref", "--format=%(refname)", "refs/heads/", "refs/nairid/")) {
		if gitSucceeds(r.repo, "cat-file", "-e", ref+":"+file) {
			return true
		}
	}
	return false
}

// fileIn says whether dir holds file: the shared clone of one job at a time is left as it is when a job goes.
func fileIn(dir, file string) bool {
	_, err := os.Stat(filepath.Join(dir, file))
	return err == nil
}

func noticesAbout(notices []string, words ...string) []string {
	return slices.DeleteFunc(slices.Clone(notices), func(text string) bool {
		return !slices.ContainsFunc(words, func(word string) bool { return strings.Contains(text, word) })
	})
}

var workNotices = []string{"Work saved", "could not save", "New commit"}

// With one job at a time, a job 0.0.143 left in progress (jb) and a job of that version that ran after it (jd)
// and could not push: jd's commit and a file are in the shared clone, on jd's branch. After the update jb's
// message runs again. jd's work is not jb's: it is never pushed, no thread is told, and jb keeps its branch.
func TestALaterJobsWorkIsNotSavedForAJobAnOlderVersionLeftInProgress(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	agent.turns = []func(string){commitIn(t, r.git, "b.txt"), commitIn(t, r.git, "d-commit.txt")}
	r.start("jb", "cmsg_b1", models.AgentModeExecute)
	r.refuseEveryPush(true)
	r.start("jd", "cmsg_d1", models.AgentModeExecute)
	r.refuseEveryPush(false)
	writeIn(t, "d-file.txt")(r.repo)
	jb, jd := r.job("jb"), r.job("jd")
	now := time.Now()
	restoreAsOlderVersion(t, r,
		olderVersionRow(jb, models.JobStatusInProgress, "cmsg_b2", now.Add(-2*time.Hour)),
		olderVersionRow(jd, models.JobStatusFailed, "cmsg_d1", now.Add(-time.Hour)))
	toldB, toldD := len(noticesForJob(r, "jb")), len(noticesForJob(r, "jd"))

	recoverAtStart(t, r)

	for _, file := range []string{"d-commit.txt", "d-file.txt"} {
		if branches := remoteBranchesWith(r, file); len(branches) > 0 {
			t.Errorf("jd's %s reached GitHub during jb's turn: %v", file, branches)
		}
		if !keptLocally(r, file) {
			t.Errorf("jd's %s is not kept in the agent's clone", file)
		}
	}
	if told := noticesAbout(noticesForJob(r, "jb")[toldB:], workNotices...); len(told) > 0 {
		t.Errorf("jb's thread was told %q", told)
	}
	if told := noticesForJob(r, "jd")[toldD:]; len(told) > 0 {
		t.Errorf("jd's thread was told %q", told)
	}
	if got := r.job("jb").BranchName; got != jb.BranchName {
		t.Errorf("jb's branch became %s (jd's is %s)", got, jd.BranchName)
	}
}

// A job 0.0.143 left in progress owns the work in its folder only while the folder is on the job's own branch.
// Here the folder is on a person's branch, on the default branch, or on no branch, with a commit and a file. After
// the update the job's message runs again: the file is set aside as no job's, never committed or pushed. With one
// job at a time the turn then runs on the job's branch, as every follow-up there does: nothing reaches GitHub, no
// thread is told, and the commit stays in the agent's clone. In a folder of its own the turn runs where the folder
// is, as every turn there does, and its end saves what the turn leaves by the usual rules.
func TestWorkOffTheJobsOwnBranchIsNotSavedForAJobAnOlderVersionLeftInProgress(t *testing.T) {
	places := []struct {
		name string
		move func(r *safetyNetRepo, dir string)
	}{
		{"a person's branch", func(r *safetyNetRepo, dir string) { r.git(dir, "checkout", "-q", "-b", "feature", "main") }},
		{"the default branch", func(r *safetyNetRepo, dir string) {
			r.git(dir, "checkout", "-q", "--ignore-other-worktrees", "main")
		}},
		{"no branch", func(r *safetyNetRepo, dir string) { r.git(dir, "checkout", "-q", "--detach") }},
	}
	for _, setup := range safetyNetSetups {
		for _, place := range places {
			t.Run(setup.name+", "+place.name, func(t *testing.T) {
				agent := &turnScriptAgent{}
				r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
				agent.turns = []func(string){commitIn(t, r.git, "j1.txt")}
				r.start("j1", "cmsg_1", models.AgentModeExecute)
				job := r.job("j1")
				dir := job.WorktreePath
				if dir == "" {
					dir = r.repo
				}
				place.move(r, dir)
				commitIn(t, r.git, "person-commit.txt")(dir)
				writeIn(t, "person-file.txt")(dir)
				restoreAsOlderVersion(t, r, olderVersionRow(job, models.JobStatusInProgress, "cmsg_cut", time.Now().Add(-time.Minute)))
				remoteBefore := r.remoteBranches()
				told := len(noticesForJob(r, "j1"))

				recoverAtStart(t, r)

				if branches := remoteBranchesWith(r, "person-file.txt"); len(branches) > 0 {
					t.Errorf("the file reached GitHub on %v", branches)
				}
				if !keptLocally(r, "person-file.txt") || r.setAside("no-job") == "" {
					t.Error("the file was not set aside as no job's")
				}
				if setup.maxConcurrency != "1" {
					return
				}
				if after := r.remoteBranches(); after != remoteBefore {
					t.Errorf("GitHub changed:\nbefore %s\nafter  %s", remoteBefore, after)
				}
				if notices := noticesAbout(noticesForJob(r, "j1")[told:], workNotices...); len(notices) > 0 {
					t.Errorf("the thread was told %q", notices)
				}
				if got := r.job("j1").BranchName; got != job.BranchName {
					t.Errorf("the job's branch became %s, want %s", got, job.BranchName)
				}
				if !keptLocally(r, "person-commit.txt") {
					t.Error("the commit is not kept in the agent's clone")
				}
			})
		}
	}
}

// cutTurnUnfinished makes j1's last message one whose turn never finished, as after a turn cut short: a start
// recovery runs again is not taken for one already done.
func cutTurnUnfinished(job *models.JobData) {
	job.ProcessedMessageID, job.StartPayload, job.LastMessage = "cmsg_cut", nil, "do it"
}

// arrangeCutTurnOnDefaultBranch leaves j1 as nairid leaves a turn cut short by a stop, with its folder on the
// default branch, a commit and a file on it. olderVersion saves the job as 0.0.143 did instead.
func arrangeCutTurnOnDefaultBranch(t *testing.T, r *safetyNetRepo, sessionLess, olderVersion bool, updatedAt time.Time) *models.JobData {
	t.Helper()
	if _, err := r.handler.appState.ChangeJob("j1", func(job *models.JobData) {
		job.Status, job.UnsavedWork, job.LastTurnAt, job.UpdatedAt = models.JobStatusInProgress, true, time.Now(), updatedAt
		cutTurnUnfinished(job)
		if sessionLess {
			job.ClaudeSessionID = ""
		}
	}); err != nil {
		t.Fatal(err)
	}
	job := r.job("j1")
	dir := job.WorktreePath
	if dir == "" {
		dir = r.repo
	}
	r.git(dir, "checkout", "-q", "--ignore-other-worktrees", "main")
	commitIn(t, r.git, "cut-commit.txt")(dir)
	writeIn(t, "cut-file.txt")(dir)
	if olderVersion {
		restoreAsOlderVersion(t, r, olderVersionRow(job, models.JobStatusInProgress, job.ProcessedMessageID, updatedAt))
	}
	return job
}

// The start path never pushes the default branch. A start run again (several jobs at a time) and a job too old to
// recover (both setups), whose cut turn left its folder on the default branch: this version's job gets its work on
// a new branch of its own, told once; a job 0.0.143 left in progress gets nothing pushed, and its work is kept
// (with one job at a time the shared clone is left as it is, for the next turn to set aside).
func TestAStartNeverPushesTheDefaultBranch(t *testing.T) {
	cases := []struct {
		name           string
		maxConcurrency string
		tooOld         bool
		olderVersion   bool
	}{
		{"a start run again", "2", false, false},
		{"a start run again, 0.0.143's job", "2", false, true},
		{"too old, one job at a time", "1", true, false},
		{"too old, several jobs at a time", "2", true, false},
		{"too old, one job at a time, 0.0.143's job", "1", true, true},
		{"too old, several jobs at a time, 0.0.143's job", "2", true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, c.maxConcurrency, agent)
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			updatedAt := time.Now()
			if c.tooOld {
				updatedAt = updatedAt.Add(-25 * time.Hour)
			}
			job := arrangeCutTurnOnDefaultBranch(t, r, !c.tooOld, c.olderVersion, updatedAt)
			mainBefore := r.git(r.remote, "rev-parse", "refs/heads/main")
			remoteBefore := r.remoteBranches()
			told := len(noticesForJob(r, "j1"))

			recoverAtStart(t, r)

			if got := r.git(r.remote, "rev-parse", "refs/heads/main"); got != mainBefore {
				t.Fatal("the default branch moved on GitHub")
			}
			notices := noticesAbout(noticesForJob(r, "j1")[told:], workNotices...)
			if c.olderVersion {
				if after := r.remoteBranches(); after != remoteBefore {
					t.Errorf("GitHub changed:\nbefore %s\nafter  %s", remoteBefore, after)
				}
				if len(notices) > 0 {
					t.Errorf("the thread was told %q", notices)
				}
				for _, file := range []string{"cut-commit.txt", "cut-file.txt"} {
					if !keptLocally(r, file) && !fileIn(r.repo, file) {
						t.Errorf("%s is not kept in the agent's clone", file)
					}
				}
				return
			}
			branches := remoteBranchesWith(r, "cut-file.txt")
			if len(branches) != 1 || branches[0] == "main" || branches[0] == job.BranchName || !strings.HasPrefix(branches[0], "nairid/") {
				t.Fatalf("the cut work is on %v, want one new branch of its own", branches)
			}
			if !r.remoteHas(branches[0], "cut-commit.txt") {
				t.Errorf("the cut commit is not on %s", branches[0])
			}
			if want := "Work saved on branch " + branches[0] + ". No PR is open."; len(notices) != 1 || notices[0] != want {
				t.Errorf("the thread was told %q, want %q once", notices, want)
			}
		})
	}
}

// A start run again (several jobs at a time) whose save of the cut turn's work fails: the job goes on, so its
// thread is told once that the work could not be saved, and the work stays in the agent's clone.
func TestAStartRunAgainWhoseSaveFailsTellsTheThreadOnceAndKeepsTheWork(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	leaveCutShortTurn(t, r, true, time.Now())
	if _, err := r.handler.appState.ChangeJob("j1", cutTurnUnfinished); err != nil {
		t.Fatal(err)
	}
	r.refuseEveryPush(true)
	told := len(noticesForJob(r, "j1"))

	recoverAtStart(t, r)

	want := "Nairi could not save this work to GitHub: the push was refused. It is still in the agent's folder. Mention the agent in this thread and ask it to push the work."
	if notices := noticesAbout(noticesForJob(r, "j1")[told:], workNotices...); len(notices) != 1 || notices[0] != want {
		t.Errorf("the thread was told %q, want %q once", notices, want)
	}
	for _, file := range []string{"cut-commit.txt", "cut-file.txt"} {
		if !keptLocally(r, file) {
			t.Errorf("%s is not kept in the agent's clone", file)
		}
	}
}

// A job too old to recover whose save fails is dropped all the same. Nobody can mention the agent for it, so its
// thread gets only the line that it was not resumed, and its work stays in the agent's clone.
func TestAJobTooOldWhoseSaveFailsKeepsItsWork(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			leaveCutShortTurn(t, r, false, time.Now().Add(-25*time.Hour))
			r.refuseEveryPush(true)
			told := len(noticesForJob(r, "j1"))

			recoverAtStart(t, r)

			want := []string{"The agent restarted and could not resume this conversation. Please send your message again."}
			if notices := noticesForJob(r, "j1")[told:]; !slices.Equal(notices, want) {
				t.Errorf("the thread was told %q, want %q", notices, want)
			}
			for _, file := range []string{"cut-commit.txt", "cut-file.txt"} {
				if !keptLocally(r, file) {
					t.Errorf("%s is not kept in the agent's clone", file)
				}
			}
		})
	}
}

// A look-only job's folder goes at a start run again and when the job is too old to recover. Nothing of a
// look-only job is committed or pushed, and no thread is told about its files, but they are kept: set aside as
// no job's.
func TestALookOnlyJobsFilesAreKeptWhenItsFolderGoesAtStart(t *testing.T) {
	for _, tooOld := range []bool{false, true} {
		name := "a start run again"
		if tooOld {
			name = "too old"
		}
		t.Run(name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, "2", agent)
			r.start("j1", "cmsg_1", models.AgentModeAsk)
			updatedAt := time.Now()
			if tooOld {
				updatedAt = updatedAt.Add(-25 * time.Hour)
			}
			if _, err := r.handler.appState.ChangeJob("j1", func(job *models.JobData) {
				job.Status, job.LastTurnAt, job.UpdatedAt = models.JobStatusInProgress, time.Now(), updatedAt
				cutTurnUnfinished(job)
				if !tooOld {
					job.ClaudeSessionID = ""
				}
			}); err != nil {
				t.Fatal(err)
			}
			writeIn(t, "look-file.txt")(r.job("j1").WorktreePath)
			remoteBefore := r.remoteBranches()
			told := len(noticesForJob(r, "j1"))

			recoverAtStart(t, r)

			if after := r.remoteBranches(); after != remoteBefore {
				t.Errorf("GitHub changed:\nbefore %s\nafter  %s", remoteBefore, after)
			}
			if notices := noticesAbout(noticesForJob(r, "j1")[told:], workNotices...); len(notices) > 0 {
				t.Errorf("the thread was told %q", notices)
			}
			if !keptLocally(r, "look-file.txt") || r.setAside("no-job") == "" {
				t.Error("the look-only job's file is not kept as no job's")
			}
		})
	}
}

// Recovery runs before the sender. The lines of the saves it makes wait in the outbox, and the sender delivers
// them once it runs, in order.
func TestTheLinesOfStartTimeSavesAreDeliveredOnceTheSenderRuns(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	branch := r.job("j1").BranchName
	leaveCutShortTurn(t, r, false, time.Now().Add(-25*time.Hour))
	httpMock := &mockHTTP{}
	sender := newMessageSenderForTest(NewConnectionState(), httpMock, &mockWS{})
	sender.SetOutbox(r.handler.appState)
	r.handler.messageSender = sender

	recoverAtStart(t, r)

	if calls := httpMock.getCalls(); len(calls) != 0 {
		t.Fatalf("%d messages went out before the sender ran", len(calls))
	}
	want := []string{
		"Work saved on branch " + branch + ". No PR is open.",
		"The agent restarted and could not resume this conversation. Please send your message again.",
	}
	go sender.processQueue()
	t.Cleanup(sender.Close)
	waitUntil(t, func() bool { return len(r.handler.appState.GetAllOutboxMessages()) == 0 })
	var sent []string
	for _, msg := range httpMock.getCalls() {
		if payload, ok := msg.Payload.(map[string]any); ok && payload["job_id"] == "j1" {
			sent = append(sent, payload["message"].(string))
		}
	}
	if !slices.Equal(sent, want) {
		t.Errorf("the sender delivered %q, want %q", sent, want)
	}
}

// A start gives the saves of jobs too old to recover one saving time. Here the remote accepts connections and
// never answers, so a push never ends by itself: it is stopped when the time is up, and once it is up no other
// job's work is sent. Every job's work stays in the agent's clone, committed on its branch or its files set aside
// under its id, and no thread is told.
func TestAStartStopsSavingTheWorkOfJobsTooOldOnceItsSavingTimeIsUp(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "3", agent)
	ids := []string{"j1", "j2", "j3"}
	for i, id := range ids {
		r.start(id, "cmsg_"+strconv.Itoa(i), models.AgentModeExecute)
		if _, err := r.handler.appState.ChangeJob(id, func(job *models.JobData) {
			job.Status, job.UnsavedWork, job.UpdatedAt = models.JobStatusInProgress, true, time.Now().Add(-25*time.Hour)
		}); err != nil {
			t.Fatal(err)
		}
		writeIn(t, id+"-file.txt")(r.job(id).WorktreePath)
	}
	r.git(r.repo, "remote", "set-url", "origin", unansweringRemote(t))
	savingTime, headTimeout := startSavingTime, clients.RemoteHeadTimeout
	startSavingTime, clients.RemoteHeadTimeout = 3*time.Second, time.Second
	t.Cleanup(func() { startSavingTime, clients.RemoteHeadTimeout = savingTime, headTimeout })

	took := recoverAtStart(t, r)

	if took > 20*time.Second {
		t.Errorf("the start waited %s for saves, with 3 seconds of saving time", took)
	}
	pushStopped, notSent := 0, 0
	for _, id := range ids {
		if !keptLocally(r, id+"-file.txt") {
			t.Errorf("the file of %s is not kept in the agent's clone", id)
		}
		if r.setAside(id) != "" {
			notSent++
		} else {
			pushStopped++
		}
		if notices := noticesAbout(noticesForJob(r, id), workNotices...); len(notices) > 0 {
			t.Errorf("%s's thread was told %q", id, notices)
		}
	}
	if pushStopped == 0 || notSent == 0 {
		t.Errorf("%d jobs' work was committed for a push that was stopped and %d jobs' files were set aside unsent, want both", pushStopped, notSent)
	}
}

// unansweringRemote accepts connections and never answers, as a remote behind a dropped network does.
func unansweringRemote(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var held []net.Conn
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, conn)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range held {
			_ = conn.Close()
		}
	})
	return "http://" + listener.Addr().String() + "/acme/api.git"
}

// One job at a time. Job jz, too old to recover, last ran in the shared clone and left a commit and a file on its
// branch. Its save at the start fails, or the start's saving time is up. Job ja's last save failed, so ja may hold
// work that is not on GitHub. At ja's next turn nothing of jz reaches GitHub or ja's thread, and jz's commit and
// file are still on the agent: the commit on jz's branch, the file on that branch or set aside under jz's id.
func TestADroppedJobsBranchIsNotSavedByTheNextJobOfTheSharedClone(t *testing.T) {
	for _, timeUp := range []bool{false, true} {
		name := "its push is refused"
		if timeUp {
			name = "the saving time is up"
		}
		t.Run(name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, "1", agent)
			r.start("ja", "cmsg_a1", models.AgentModeExecute)
			if _, err := r.handler.appState.ChangeJob("ja", func(job *models.JobData) {
				job.UnsavedWork, job.LastTurnAt = true, time.Now().Add(-time.Hour)
			}); err != nil {
				t.Fatal(err)
			}
			r.start("jz", "cmsg_z1", models.AgentModeExecute)
			droppedBranch := r.job("jz").BranchName
			if _, err := r.handler.appState.ChangeJob("jz", func(job *models.JobData) {
				job.Status, job.UnsavedWork, job.LastTurnAt = models.JobStatusInProgress, true, time.Now()
				job.UpdatedAt = time.Now().Add(-25 * time.Hour)
			}); err != nil {
				t.Fatal(err)
			}
			commitIn(t, r.git, "dropped-commit.txt")(r.repo)
			writeIn(t, "dropped-file.txt")(r.repo)
			if timeUp {
				savingTime := startSavingTime
				startSavingTime = 0
				t.Cleanup(func() { startSavingTime = savingTime })
			} else {
				r.refuseEveryPush(true)
			}
			recoverAtStart(t, r)
			r.refuseEveryPush(false)
			told := len(noticesForJob(r, "ja"))

			r.reply("ja", "cmsg_a2")

			for _, file := range []string{"dropped-commit.txt", "dropped-file.txt"} {
				if branches := remoteBranchesWith(r, file); len(branches) > 0 {
					t.Errorf("%s reached GitHub on %v", file, branches)
				}
				if !keptLocally(r, file) {
					t.Errorf("%s is not kept on the agent", file)
				}
			}
			if notices := noticesForJob(r, "ja")[told:]; slices.ContainsFunc(notices, func(text string) bool { return strings.Contains(text, droppedBranch) }) {
				t.Errorf("ja's thread was told %q", notices)
			}
			if got := r.job("ja").BranchName; got == droppedBranch {
				t.Errorf("ja's branch became the dropped job's %s", got)
			}
			if !gitSucceeds(r.repo, "cat-file", "-e", droppedBranch+":dropped-commit.txt") {
				t.Errorf("the dropped job's commit is not on its branch %s", droppedBranch)
			}
			if timeUp && r.setAside("jz") == "" {
				t.Error("the dropped job's file is not set aside under its id")
			}
		})
	}
}

// One job at a time. Job jz, too old to recover, ends with its save failed while a turn of job ja runs in the
// shared clone. The folder is the running turn's: nothing in it is set aside under jz's id, and it stays on the
// branch it is on.
func TestADroppedJobLeavesTheSharedCloneAsItIsWhileATurnRuns(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	r.start("jz", "cmsg_z1", models.AgentModeExecute)
	dropped := r.job("jz")
	writeIn(t, "turn-file.txt")(r.repo)
	branchBefore := r.git(r.repo, "branch", "--show-current")

	turn := r.handler.turns.Begin("ja")
	r.handler.keepBeforeJobEnds(*dropped)
	r.handler.turns.End("ja", turn)

	if !fileIn(r.repo, "turn-file.txt") {
		t.Error("the running turn's file left the folder")
	}
	if got := r.setAside("jz"); got != "" {
		t.Errorf("the folder's files were set aside under the dropped job's id: %s", got)
	}
	if got := r.git(r.repo, "branch", "--show-current"); got != branchBefore {
		t.Errorf("the folder moved from %s to %s", branchBefore, got)
	}
}
