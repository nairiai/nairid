package handlers

import (
	"context"
	"strings"
	"testing"

	"nairid/models"
)

// Work the thread was told twice could not be saved is saved at the start of the first turn whose push GitHub
// takes, and that turn tells the thread once where it is. The line answers the message whose turn could not
// save the work; the thread is the job's either way.
func TestWorkThatCouldNotBeSavedIsToldOnceWhenItIsSaved(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			agent := &turnScriptAgent{}
			r := newSafetyNetRepo(t, setup.maxConcurrency, agent)
			agent.turns = []func(string){writeIn(t, "turn1.txt"), writeIn(t, "turn2.txt"), func(string) {}, func(string) {}}
			couldNotSave := "Nairi could not save this work to GitHub: the push was refused. It is still in the agent's folder. Mention the agent in this thread and ask it to push the work."
			r.refuseEveryPush(true)

			first := r.start("j1", "cmsg_1", models.AgentModeExecute)
			second := r.reply("j1", "cmsg_2")
			if strings.Join(first, "|") != couldNotSave || strings.Join(second, "|") != couldNotSave {
				t.Fatalf("turns 1 and 2 told %q and %q, want %q each", first, second, couldNotSave)
			}
			r.refuseEveryPush(false)
			told := len(noticesForJob(r, "j1"))

			if err := r.handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_3")); err != nil {
				t.Fatalf("turn 3: %v", err)
			}
			third := noticesForJob(r, "j1")[told:]
			branch := r.job("j1").BranchName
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
		})
	}
}
