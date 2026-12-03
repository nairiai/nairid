package handlers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A repo of a job folder whose work cannot be saved is told once while nothing changes. It is told again for new
// work or another reason, and once the work is on GitHub a later failure is told again. Here a person pushed a
// commit to acme/web's job branch on GitHub, so nairid's push of that branch is refused until the agent brings
// its branch up to date and pushes it, as the line asks.
func TestACouldNotSaveLineOfAJobFolderRepoIsToldOncePerState(t *testing.T) {
	f := newJobFolderFixture(t)
	told := 0
	couldNotSave := func(reason string) []string {
		return []string{"Nairi could not save the work in acme/web to GitHub: " + reason +
			". It is still in the agent's folder. Mention the agent in this thread and ask it to push the work."}
	}
	expect := func(turn string, want []string) {
		t.Helper()
		if got := f.newTexts(t, &told); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%s told %q, want %q", turn, got, want)
		}
	}
	storedTold := func() string {
		for _, repo := range f.job(t, "j1").Repos {
			if repo.Repo == "acme/web" {
				return repo.CouldNotSaveTold
			}
		}
		return ""
	}

	f.agent.duringRun = func(string) { f.leave(t, "j1", "acme/web", "shared.txt") }
	f.start(t, "j1", "cmsg_1")
	f.agent.duringRun = nil
	branch := f.job(t, "j1").BranchName
	expect("turn 1", []string{"Work saved on branch " + branch + " in acme/web. No PR is open."})

	person := t.TempDir()
	f.git(person, "clone", "-q", "--branch", branch, f.remoteOf(t, f.web), ".")
	writeText(t, person, "person.txt", "a person's file\n")
	f.git(person, "add", "person.txt")
	f.git(person, "commit", "-q", "-m", "a person's commit")
	f.git(person, "push", "-q", "origin", branch)

	f.turnLeaving(t, "j1", "cmsg_2", "acme/web/turn2.txt")
	expect("turn 2, new work whose push is refused", couldNotSave("the push was refused"))
	if storedTold() == "" {
		t.Errorf("the line told for acme/web is not stored")
	}
	f.reply(t, "j1", "cmsg_3")
	expect("turn 3, nothing new", nil)
	f.reply(t, "j1", "cmsg_4")
	expect("turn 4, nothing new", nil)

	f.turnLeaving(t, "j1", "cmsg_5", "acme/web/turn5.txt")
	expect("turn 5, new work", couldNotSave("the push was refused"))

	f.turnLeaving(t, "j1", "cmsg_6", "acme/api/turn6.txt")
	expect("turn 6, work in acme/api only", []string{"Work saved on branch " + branch + " in acme/api. No PR is open."})

	web := filepath.Join(f.folderOf("j1"), "acme", "web")
	f.agent.duringRun = func(string) {
		f.git(web, "fetch", "-q", "origin")
		f.git(web, "merge", "-q", "--no-edit", "origin/"+branch)
		f.git(web, "push", "-q", "origin", "HEAD:refs/heads/"+branch)
	}
	f.reply(t, "j1", "cmsg_7")
	f.agent.duringRun = nil
	expect("turn 7, the agent pushed its branch itself", nil)
	if got := storedTold(); got != "" {
		t.Errorf("after the work reached GitHub the stored line is %q, want none", got)
	}

	f.refusePushes(t, f.web, true)
	f.turnLeaving(t, "j1", "cmsg_8", "acme/web/turn8.txt")
	expect("turn 8, refused again", couldNotSave("the push was refused"))
	hooks := filepath.Join(f.git(web, "rev-parse", "--path-format=absolute", "--git-common-dir"), "hooks")
	if err := os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.turnLeaving(t, "j1", "cmsg_9", "acme/web/turn9.txt")
	expect("turn 9, another reason", couldNotSave("the commit was refused"))
	f.reply(t, "j1", "cmsg_10")
	expect("turn 10, nothing new", nil)
}

// While acme/web's commit is refused, the agent leaves a new file in each of two turns. Each new file is new work
// that is not on GitHub, so each is told; a turn that leaves nothing new is not.
func TestACouldNotSaveLineIsToldAgainForNewFilesWhileTheCommitIsRefused(t *testing.T) {
	f := newJobFolderFixture(t)
	told := 0
	f.agent.duringRun = func(string) { f.leave(t, "j1", "acme/web", "first.txt") }
	f.start(t, "j1", "cmsg_1")
	f.agent.duringRun = nil
	f.newTexts(t, &told)
	web := filepath.Join(f.folderOf("j1"), "acme", "web")
	hooks := filepath.Join(f.git(web, "rev-parse", "--path-format=absolute", "--git-common-dir"), "hooks")
	if err := os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	refused := []string{"Nairi could not save the work in acme/web to GitHub: the commit was refused. " +
		"It is still in the agent's folder. Mention the agent in this thread and ask it to push the work."}
	for _, turn := range []struct {
		name, message, file string
		want                []string
	}{
		{"turn 2, a new file", "cmsg_2", "acme/web/a.txt", refused},
		{"turn 3, another new file", "cmsg_3", "acme/web/b.txt", refused},
		{"turn 4, nothing new", "cmsg_4", "", nil},
	} {
		if turn.file == "" {
			f.reply(t, "j1", turn.message)
		} else {
			f.turnLeaving(t, "j1", turn.message, turn.file)
		}
		if got := f.newTexts(t, &told); strings.Join(got, "|") != strings.Join(turn.want, "|") {
			t.Errorf("%s told %q, want %q", turn.name, got, turn.want)
		}
	}
}
