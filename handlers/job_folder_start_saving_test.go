package handlers

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"nairid/models"
)

// A job laid out in a job folder that is too old to recover, found once the start's saving time is up: nothing
// in its folder is committed or pushed, the folder keeps the work, and the thread is told once where it is.
func TestAJobFolderJobTooOldFoundAfterTheStartsSavingTimeIsToldWhereItsWorkIs(t *testing.T) {
	f := newJobFolderFixture(t)
	f.start(t, "j1", "cmsg_1")
	branch := f.job(t, "j1").BranchName
	f.crashDuringFollowUp(t, "j1", "cmsg_2", func() { f.leave(t, "j1", "acme/web", "w.txt") })
	f.restart(t)
	if _, err := f.handler.appState.ChangeJob("j1", func(job *models.JobData) {
		job.UpdatedAt = time.Now().Add(-25 * time.Hour)
	}); err != nil {
		t.Fatal(err)
	}
	web := filepath.Join(f.folderOf("j1"), "acme", "web")
	head := f.git(web, "rev-parse", "HEAD")
	savingTime := startSavingTime
	startSavingTime = 0
	t.Cleanup(func() { startSavingTime = savingTime })

	f.recover(t)

	texts, _ := f.sent(t)
	want := fmt.Sprintf(jobEndedUnsavedText, branchInRepo(branch, "acme/web"))
	told := 0
	for _, text := range texts {
		if text == want {
			told++
		}
	}
	if told != 1 || slices.ContainsFunc(texts, func(text string) bool {
		return text == fmt.Sprintf(repoWorkSavedText, branchInRepo(branch, "acme/web"))
	}) {
		t.Errorf("the thread got %q, want %q once", texts, want)
	}
	if after := f.git(web, "rev-parse", "HEAD"); after != head {
		t.Errorf("acme/web moved from %s to %s", head, after)
	}
	if status := f.git(web, "status", "--porcelain"); status != "?? w.txt" {
		t.Errorf("acme/web holds %q, want the job's file as it was left", status)
	}
	if exec.Command("git", "-C", f.remoteOf(t, f.web), "cat-file", "-e", "refs/heads/"+branch+":w.txt").Run() == nil {
		t.Error("the work was pushed after the saving time was up")
	}
}
