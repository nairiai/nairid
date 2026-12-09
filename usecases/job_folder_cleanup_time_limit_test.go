//go:build !windows

package usecases

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nairid/clients"
	"nairid/internal/testsupport"
)

// slowGitHub puts a gh first on PATH that writes down each call and answers a PR lookup with no PR only after
// seconds, as a GitHub that hangs does.
func slowGitHub(t *testing.T, seconds string) (calls func() []string) {
	t.Helper()
	dir := t.TempDir()
	record := filepath.Join(dir, "calls")
	testsupport.WriteScript(t, filepath.Join(dir, "gh"),
		"#!/bin/sh\necho \"$1 $2\" >> '"+record+"'\nsleep "+seconds+"\necho '[]'\n")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() []string {
		content, _ := os.ReadFile(record)
		return strings.FieldsFunc(string(content), func(r rune) bool { return r == '\n' })
	}
}

// One clean-up pass has a time limit. Once it is reached the pass asks GitHub no more, a lookup that runs is
// stopped, and every folder it has not decided on is kept, with one log line for the pass.
func TestCleanupOrphanedJobFolders_StopsAskingGitHubAtItsTimeLimitAndKeepsTheRest(t *testing.T) {
	limit, lookup := JobFolderCleanupTimeLimit, clients.PullRequestLookupTimeout
	JobFolderCleanupTimeLimit, clients.PullRequestLookupTimeout = time.Second, 20*time.Second
	t.Cleanup(func() { JobFolderCleanupTimeLimit, clients.PullRequestLookupTimeout = limit, lookup })
	f := newJobFoldersFixture(t)
	calls := slowGitHub(t, "8")
	folders := f.jobFolders(t)
	var kept []string
	for _, jobID := range []string{"job_1", "job_2", "job_3"} {
		folder, repos, done := f.makeJobFolder(t, folders, jobID)
		done()
		web := repos[1].WorktreePath
		f.git(web, "checkout", "-q", "-b", "nairid/agent-named-"+jobID)
		f.git(web, "commit", "-q", "--allow-empty", "-m", "on no branch of origin")
		kept = append(kept, folder)
	}
	logs := testsupport.CaptureLog(t)
	started := time.Now()

	if err := folders.CleanupOrphanedJobFolders(); err != nil {
		t.Fatalf("CleanupOrphanedJobFolders: %v", err)
	}

	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("the pass took %s, want it stopped soon after its limit of %s", took, JobFolderCleanupTimeLimit)
	}
	for _, folder := range kept {
		if !pathExists(folder) {
			t.Errorf("the clean-up removed %s, whose work GitHub was not asked about", folder)
		}
	}
	if got := calls(); len(got) != 1 {
		t.Errorf("GitHub was asked %d times, want once before the limit: %q", len(got), got)
	}
	if got := strings.Count(logs.String(), "reached its time limit of 1s and stopped asking GitHub"); got != 1 {
		t.Errorf("the limit was logged %d times, want once:\n%s", got, logs.String())
	}
	if !strings.Contains(logs.String(), "and 2 it did not look at") {
		t.Errorf("the log does not count the folders not looked at:\n%s", logs.String())
	}
}
