package handlers

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nairid/models"
)

// saveAsAnOlderVersionDid writes the jobs as 0.0.142 and 0.0.143 write them (the two save the same keys) and
// loads them as this version does when it starts after the update. The job cutShort is saved as 0.0.143 saves a
// turn that is still running: in progress, with the turn's message, and none of this version's keys.
func saveAsAnOlderVersionDid(t *testing.T, r *safetyNetRepo, cutShort, cutShortMessageID string) {
	t.Helper()
	jobs := map[string]map[string]any{}
	for id, job := range r.handler.appState.GetAllJobs() {
		saved := map[string]any{
			"job_id": job.JobID, "branch_name": job.BranchName, "claude_session_id": job.ClaudeSessionID,
			"pull_request_id": job.PullRequestID, "last_message": job.LastMessage, "processed_message_id": job.ProcessedMessageID,
			"message_link": job.MessageLink, "status": job.Status, "mode": job.Mode, "updated_at": job.UpdatedAt,
		}
		if job.WorktreePath != "" {
			saved["worktree_path"] = job.WorktreePath
		}
		if id == cutShort {
			saved["status"], saved["processed_message_id"], saved["updated_at"] = models.JobStatusInProgress, cutShortMessageID, time.Now()
		}
		jobs[id] = saved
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

// noticesForJob gives every text posted into the job's thread, whatever message it answers.
func noticesForJob(r *safetyNetRepo, jobID string) []string {
	time.Sleep(150 * time.Millisecond)
	var texts []string
	for _, msg := range r.box.ofType(models.MessageTypeSystemMessage) {
		if payload, ok := msg.Payload.(models.SystemMessagePayload); ok && payload.JobID == jobID {
			texts = append(texts, payload.Message)
		}
	}
	return texts
}

func pushPersonsCommit(t *testing.T, r *safetyNetRepo, branch, file string) {
	t.Helper()
	other := t.TempDir()
	r.git(other, "clone", "-q", "--branch", branch, r.remote, ".")
	writeText(t, other, file, "remote\n")
	r.git(other, "add", file)
	r.git(other, "commit", "-q", "-m", "a person's commit")
	r.git(other, "push", "-q", "origin", branch)
}

func leaveInterruptedEdits(t *testing.T, r *safetyNetRepo, dir string) {
	t.Helper()
	writeText(t, dir, "tracked.txt", "v2-interrupted\n")
	writeText(t, dir, "README.md", "staged\n")
	writeText(t, dir, "new.txt", "untracked\n")
	r.git(dir, "add", "README.md")
}

func remoteFile(r *safetyNetRepo, branch, file string) string {
	out, err := exec.Command("git", "-C", r.remote, "show", "refs/heads/"+branch+":"+file).Output()
	if err != nil {
		return ""
	}
	return string(out)
}

// A turn cut short while 0.0.142 or 0.0.143 ran it (the update's own restart does this) left edits in the job's
// folder. After the update its message runs again: the edits are the job's. They are committed on its branch and
// pushed, never set aside and never put on the default branch, the agent finds them, and the thread gets the one
// line any saved work gets.
func TestATurnAnOlderVersionLeftUnfinishedKeepsItsEditsAfterTheUpdate(t *testing.T) {
	for _, setup := range safetyNetSetups {
		for _, onGitHub := range []string{"nothing new", "a new commit", "a conflicting commit"} {
			t.Run(setup.name+", on GitHub "+onGitHub, func(t *testing.T) {
				agent := &turnScriptAgent{}
				r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
				found := map[string]string{}
				agent.turns = []func(string){
					func(dir string) {
						writeText(t, dir, "tracked.txt", "v1\n")
						r.git(dir, "add", "tracked.txt")
						r.git(dir, "commit", "-q", "-m", "agent: v1")
						r.git(dir, "push", "-q", "-u", "origin", "HEAD")
					},
					func(dir string) {
						for _, name := range []string{"tracked.txt", "README.md", "new.txt", "remote.txt"} {
							content, _ := os.ReadFile(filepath.Join(dir, name))
							found[name] = string(content)
						}
					},
				}
				r.start("j1", "cmsg_1", models.AgentModeExecute)
				job := r.job("j1")
				oldBranch, dir := job.BranchName, cmp.Or(job.WorktreePath, r.repo)
				mainBefore := r.git(r.remote, "rev-parse", "refs/heads/main")
				switch onGitHub {
				case "a new commit":
					pushPersonsCommit(t, r, oldBranch, "remote.txt")
				case "a conflicting commit":
					pushPersonsCommit(t, r, oldBranch, "tracked.txt")
				}
				saveAsAnOlderVersionDid(t, r, "j1", "cmsg_2")
				leaveInterruptedEdits(t, r, dir)
				before := len(noticesForJob(r, "j1"))

				if err := r.handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_2")); err != nil {
					t.Fatalf("the message of the cut-short turn failed, the thread gets %q", errorMessageText(err))
				}

				want := map[string]string{"tracked.txt": "v2-interrupted\n", "README.md": "staged\n", "new.txt": "untracked\n"}
				if onGitHub == "a new commit" {
					want["remote.txt"] = "remote\n"
				}
				for name, content := range want {
					if found[name] != content {
						t.Errorf("the agent found %q in %s, want %q", found[name], name, content)
					}
				}
				if refs := r.git(r.repo, "for-each-ref", "--format=%(refname)", "refs/nairid/set-aside/"); refs != "" {
					t.Errorf("the edits were set aside: %s", refs)
				}
				if stash := r.git(r.repo, "stash", "list"); stash != "" {
					t.Errorf("the edits went to the stash list: %q", stash)
				}
				stored := r.job("j1").BranchName
				for name, content := range map[string]string{"tracked.txt": "v2-interrupted\n", "README.md": "staged\n", "new.txt": "untracked\n"} {
					if got := remoteFile(r, stored, name); got != content {
						t.Errorf("%s on GitHub's %s is %q, want %q", name, stored, got, content)
					}
				}
				if onGitHub == "a conflicting commit" {
					if stored == oldBranch {
						t.Errorf("the job stayed on %s, whose commit on GitHub conflicts with its work", oldBranch)
					}
					if got := remoteFile(r, oldBranch, "tracked.txt"); got != "remote\n" {
						t.Errorf("the person's commit on %s changed: tracked.txt %q", oldBranch, got)
					}
				}
				if got := r.git(r.remote, "rev-parse", "refs/heads/main"); got != mainBefore {
					t.Errorf("the default branch moved")
				}
				notices := noticesForJob(r, "j1")[before:]
				if want := []string{"Work saved on branch " + stored + ". No PR is open."}; strings.Join(notices, "|") != strings.Join(want, "|") {
					t.Errorf("thread %q, want %q", notices, want)
				}
			})
		}
	}
}

// With one job at a time, the job whose turn an older version left unfinished owns what is in the shared clone,
// also when another job's message comes first and other jobs of that version were finished. Its edits go to its
// own branch and its own thread, and it finds them at its next turn.
func TestTheSharedCloneBelongsToTheTurnAnOlderVersionLeftUnfinished(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	var found string
	agent.turns = []func(string){
		commitIn(t, r.git, "j1.txt"),
		commitIn(t, r.git, "j3.txt"),
		commitIn(t, r.git, "j2.txt"),
		func(string) {},
		func(dir string) {
			content, _ := os.ReadFile(filepath.Join(dir, "tracked.txt"))
			found = string(content)
		},
	}
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	r.start("j3", "cmsg_3", models.AgentModeExecute)
	r.start("j2", "cmsg_2", models.AgentModeExecute)
	j1Branch, j2Branch, j3Branch := r.job("j1").BranchName, r.job("j2").BranchName, r.job("j3").BranchName
	saveAsAnOlderVersionDid(t, r, "j2", "cmsg_2b")
	leaveInterruptedEdits(t, r, r.repo)
	toldBefore := len(noticesForJob(r, "j2"))

	r.reply("j1", "cmsg_1b")

	if refs := r.git(r.repo, "for-each-ref", "--format=%(refname)", "refs/nairid/set-aside/"); refs != "" {
		t.Errorf("the edits were set aside: %s", refs)
	}
	if got := remoteFile(r, j2Branch, "tracked.txt"); got != "v2-interrupted\n" {
		t.Errorf("tracked.txt on GitHub's %s is %q, want the cut-short edit", j2Branch, got)
	}
	for _, branch := range []string{j1Branch, j3Branch} {
		if got := remoteFile(r, branch, "new.txt"); got != "" {
			t.Errorf("the edits of j2 went to %s", branch)
		}
	}
	if notices, want := noticesForJob(r, "j2")[toldBefore:], "Work saved on branch "+j2Branch+". No PR is open."; len(notices) != 1 || notices[0] != want {
		t.Errorf("j2's thread %q, want %q", notices, want)
	}

	r.reply("j2", "cmsg_2b")
	if found != "v2-interrupted\n" {
		t.Errorf("j2's agent found %q in tracked.txt, want its cut-short edit", found)
	}
}

// Only a turn left in progress counts. A file found after a turn an older version finished is no job's work, as
// after a turn this version finished: it is set aside and never pushed.
func TestAFileFoundAfterATurnAnOlderVersionFinishedIsNeverPushed(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			agent.turns = []func(string){commitIn(t, r.git, "fix.txt"), func(string) {}}
			r.start("j1", "cmsg_1", models.AgentModeExecute)
			job := r.job("j1")
			saveAsAnOlderVersionDid(t, r, "", "")
			writeText(t, cmp.Or(job.WorktreePath, r.repo), "by-hand.txt", "a person's file\n")

			r.reply("j1", "cmsg_2")

			if branches := remoteBranchesWith(r, "by-hand.txt"); len(branches) != 0 {
				t.Errorf("a file put in by hand was pushed to %v", branches)
			}
			if refs := r.setAside("no-job"); refs == "" {
				t.Errorf("the file put in by hand was not set aside")
			}
		})
	}
}

// The shared clone's owner is the job whose turn began last. A job an older version left in progress began its
// turn before every turn this version stored, and after every turn that version finished. Two turns that began
// at the same time leave no owner.
func TestTheOwnerOfTheSharedCloneAcrossAnUpdate(t *testing.T) {
	now := time.Now()
	older := func(id string, status models.JobStatus, updated time.Time) models.JobData {
		return models.JobData{JobID: id, BranchName: "nairid/" + id, Status: status, Mode: models.AgentModeExecute, UpdatedAt: updated}
	}
	newer := func(id string, lastTurn time.Time, unsaved bool) models.JobData {
		return models.JobData{JobID: id, BranchName: "nairid/" + id, Status: models.JobStatusCompleted, Mode: models.AgentModeExecute,
			UpdatedAt: lastTurn, LastTurnAt: lastTurn, UnsavedWork: unsaved}
	}
	cases := []struct {
		name string
		jobs []models.JobData
		want string
	}{
		{"an older version's jobs, one left in progress", []models.JobData{
			older("a", models.JobStatusCompleted, now.Add(-time.Minute)), older("b", models.JobStatusInProgress, now.Add(-2*time.Hour)),
			older("c", models.JobStatusCompleted, now), older("d", models.JobStatusFailed, now)}, "b"},
		{"two left in progress, the later one", []models.JobData{
			older("a", models.JobStatusInProgress, now.Add(-time.Hour)), older("b", models.JobStatusInProgress, now)}, "b"},
		{"an older version's jobs, all finished", []models.JobData{
			older("a", models.JobStatusCompleted, now), older("b", models.JobStatusFailed, now)}, ""},
		{"this version's turn after the update", []models.JobData{
			older("a", models.JobStatusInProgress, now.Add(-time.Hour)), newer("b", now, true)}, "b"},
		{"this version's turn after the update left nothing", []models.JobData{
			older("a", models.JobStatusInProgress, now.Add(-time.Hour)), newer("b", now, false)}, ""},
		{"this version's jobs only", []models.JobData{newer("a", now, true), newer("b", now.Add(-time.Minute), true)}, "a"},
		{"two left in progress at the same time", []models.JobData{
			older("a", models.JobStatusInProgress, now), older("b", models.JobStatusInProgress, now)}, ""},
		{"this version's turns at the same time", []models.JobData{
			newer("a", now, true), newer("b", now, true), newer("c", now.Add(-time.Minute), true)}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newSafetyNetRepo(t, "1", &turnScriptAgent{})
			for _, job := range c.jobs {
				if err := r.handler.appState.UpdateJobData(job.JobID, job); err != nil {
					t.Fatal(err)
				}
			}
			for range 20 {
				got := ""
				if owner := r.handler.ownerOfSharedClone(); owner != nil {
					got = owner.JobID
				}
				if got != c.want {
					t.Fatalf("owner %q, want %q", got, c.want)
				}
			}
		})
	}
}
