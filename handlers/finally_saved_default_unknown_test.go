package handlers

import (
	"context"
	"strings"
	"testing"

	"nairid/models"
)

// While GitHub names no default branch for the repository, nairid pushes nothing and the thread is told the work
// could not be saved. The first turn after GitHub names it again saves that work before the agent runs and tells
// the thread once where it is. With several jobs at a time; with one job at a time the follow-up stops earlier,
// as on 0.0.143 (piece 18's known limit).
func TestWorkHeldBackWhileTheDefaultIsUnknownIsToldOnceWhenItIsSaved(t *testing.T) {
	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "2", agent)
	hideDefault := func(dir string) {
		writeIn(t, "turn1.txt")(dir)
		r.git(r.remote, "symbolic-ref", "HEAD", "refs/heads/unborn")
	}
	agent.turns = []func(string){hideDefault, writeIn(t, "turn2.txt"), func(string) {}, func(string) {}}

	first := r.start("j1", "cmsg_1", models.AgentModeExecute)
	second := r.reply("j1", "cmsg_2")
	for i, told := range [][]string{first, second} {
		if len(told) != 1 || !strings.HasPrefix(told[0], "Nairi could not save this work to GitHub: ") {
			t.Fatalf("turn %d told %q, want the could-not-save line once", i+1, told)
		}
	}
	branch := r.job("j1").BranchName
	if r.remoteHas(branch, "turn1.txt") {
		t.Fatalf("%s was pushed while GitHub named no default branch", branch)
	}

	r.git(r.remote, "symbolic-ref", "HEAD", "refs/heads/main")
	told := len(noticesForJob(r, "j1"))
	if err := r.handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_3")); err != nil {
		t.Fatalf("turn 3: %v", err)
	}
	third := noticesForJob(r, "j1")[told:]
	branch = r.job("j1").BranchName
	if want := "Work saved on branch " + branch + ". No PR is open."; strings.Join(third, "|") != want {
		t.Errorf("turn 3 told %q, want %q once", third, want)
	}
	if !r.remoteHas(branch, "turn1.txt") || !r.remoteHas(branch, "turn2.txt") {
		t.Errorf("the work of turns 1 and 2 is not on GitHub's %s", branch)
	}

	r.reply("j1", "cmsg_4")
	if fourth := noticesForJob(r, "j1")[told+len(third):]; len(fourth) != 0 {
		t.Errorf("turn 4 told %q, want nothing", fourth)
	}
}
