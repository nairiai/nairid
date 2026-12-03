package handlers

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nairid/models"
)

// A job folder whose work nairid cannot read is left as it is for the turn: no pull runs on it, so its
// files can reach neither a failed pull nor the stash list.
func TestAJobFolderNairidCannotReadIsNotPulled(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	wrapper := t.TempDir()
	unreadable, calls := filepath.Join(wrapper, "unreadable"), filepath.Join(wrapper, "calls")
	script := "#!/bin/sh\nif [ -f '" + unreadable + "' ]; then\n" +
		"  echo \"$*\" >> '" + calls + "'\n" +
		"  if [ \"$1 $2 $3\" = \"rev-list --count HEAD\" ]; then exit 128; fi\n" +
		"fi\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(wrapper, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", wrapper+string(os.PathListSeparator)+os.Getenv("PATH"))
	var seen string
	agent.turns = []func(string){
		func(dir string) { writeText(t, dir, "f.txt", "base\n") },
		func(dir string) {
			_ = os.Remove(unreadable)
			content, _ := os.ReadFile(filepath.Join(dir, "f.txt"))
			seen = string(content)
		},
	}
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	job := r.job("j1")
	if _, err := r.handler.appState.ChangeJob("j1", func(stored *models.JobData) {
		stored.UnsavedWork, stored.Status = true, models.JobStatusInProgress
	}); err != nil {
		t.Fatal(err)
	}
	writeText(t, job.WorktreePath, "f.txt", "interrupted\n")
	mark(t, unreadable)

	if err := r.handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_2")); err != nil {
		t.Fatalf("the turn failed, the thread gets %q", errorMessageText(err))
	}
	r.noticesOf("cmsg_2")

	ran, _ := os.ReadFile(calls)
	for _, call := range strings.Split(string(ran), "\n") {
		if strings.HasPrefix(call, "pull") || strings.HasPrefix(call, "stash") {
			t.Errorf("git %s ran on a folder nairid could not read", call)
		}
	}
	if seen != "interrupted\n" {
		t.Errorf("the agent saw %q, want the folder as it was", seen)
	}
	if stash := r.git(r.repo, "stash", "list"); stash != "" {
		t.Errorf("work went to the stash list: %q", stash)
	}
	if got, _ := exec.Command("git", "-C", r.remote, "show", "refs/heads/"+r.job("j1").BranchName+":f.txt").Output(); string(got) != "interrupted\n" {
		t.Errorf("f.txt on GitHub after the turn = %q, want the work saved", got)
	}
}
