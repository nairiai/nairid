package handlers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gammazero/workerpool"

	"nairid/models"
)

// An agent with two repos whose 0.0.143 ran one repo, one job at a time, in the home folder. That version left a
// job in progress. A person now works in the home folder on a branch of their own, with a file of their own. After
// the update the old job's message runs again: the person's branch is never committed on, pushed or named in a
// thread, and their file is kept, set aside as no job's.
func TestAPersonsBranchInTheHomeFolderIsNotSavedForAJobAnOlderVersionLeftInProgress(t *testing.T) {
	f := newJobFolderFixture(t)
	oldBranch := "nairid/old-job-20261203-000000"
	f.git(f.api, "branch", oldBranch)
	f.git(f.api, "push", "-q", "origin", oldBranch)
	f.git(f.api, "checkout", "-q", "-b", "mine")
	writeText(t, f.api, "person-api.txt", "the person's own file\n")
	logBefore := f.git(f.api, "log", "--format=%H", "mine")
	row := map[string]any{
		"job_id": "j0", "branch_name": oldBranch, "claude_session_id": "session-0", "processed_message_id": "cmsg_cut",
		"status": models.JobStatusInProgress, "mode": models.AgentModeExecute, "updated_at": time.Now().Add(-time.Minute),
	}
	raw, err := json.Marshal(map[string]any{"agent_id": "agent", "jobs": map[string]any{"j0": row}, "queued_messages": map[string]any{}})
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
	if err := f.handler.appState.Restore(loaded.Jobs, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	pool := workerpool.New(1)
	dispatcher := NewJobDispatcher(f.handler, pool, f.handler.appState)
	f.handler.SetJobEvictor(dispatcher)
	RecoverJobs(f.handler.appState, f.handler.gitUseCase, dispatcher, f.handler)
	pool.StopWait()
	waitForRecoveryPosts()

	remote := f.remoteOf(t, f.api)
	if refs := f.git(remote, "for-each-ref", "--format=%(refname)", "refs/heads/mine"); refs != "" {
		t.Errorf("the person's branch was pushed")
	}
	for _, branch := range strings.Fields(f.git(remote, "for-each-ref", "--format=%(refname)", "refs/heads/")) {
		if gitSucceeds(remote, "cat-file", "-e", branch+":person-api.txt") {
			t.Errorf("the person's file reached GitHub on %s", branch)
		}
	}
	if logAfter := f.git(f.api, "log", "--format=%H", "mine"); logAfter != logBefore {
		t.Errorf("the person's branch got commits:\nbefore %s\nafter  %s", logBefore, logAfter)
	}
	texts, _ := f.sent(t)
	for _, text := range texts {
		if strings.Contains(text, "Work saved") || strings.Contains(text, "could not save") || strings.Contains(text, "mine") {
			t.Errorf("a thread was told %q", text)
		}
	}
	setAside := f.git(f.api, "for-each-ref", "--format=%(refname)", "refs/nairid/set-aside/no-job/")
	if setAside == "" || !gitSucceeds(f.api, "cat-file", "-e", strings.Fields(setAside)[0]+":person-api.txt") {
		t.Error("the person's file is not kept as no job's")
	}
}
