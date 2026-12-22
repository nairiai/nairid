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

const extraClonesTestLogin = "ghs_p31UsecaseLoginNeverShown"

type extraClonesFixture struct {
	ownerDir   string
	homeClone  string
	homeConfig string
	fake       *testsupport.FakeAgentUser
	logs       *testsupport.LogBuffer
}

// newExtraClonesFixture is a hosted agent whose home clone, acme/api, is where the hosted image clones it, in
// /home/agentrunner/repos/acme/api with /home standing in a temp folder. remotes are on the fake GitHub.
func newExtraClonesFixture(t *testing.T, remotes ...string) *extraClonesFixture {
	t.Helper()
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	t.Setenv("AGENT_HTTP_PROXY", "")
	t.Setenv("GH_TOKEN", extraClonesTestLogin)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("HOME", t.TempDir())
	homes, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	original := agentHomesDir
	agentHomesDir = homes
	t.Cleanup(func() { agentHomesDir = original })

	f := &extraClonesFixture{ownerDir: filepath.Join(homes, "agentrunner", "repos", "acme")}
	f.fake = testsupport.InstallFakeAgentUser(t)
	apiRemote := f.fake.MakeRemote(t, "acme/api")
	for _, remote := range remotes {
		f.fake.MakeRemote(t, remote)
	}
	if err := os.MkdirAll(f.ownerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	f.homeClone = filepath.Join(f.ownerDir, "api")
	f.fake.Git(t, f.ownerDir, "clone", "-q", apiRemote, f.homeClone)
	f.fake.Git(t, f.homeClone, "remote", "set-url", "origin",
		"https://x-access-token:CCASECRET_GH_TOKEN@github.com/acme/api.git")
	f.homeConfig = readFile(t, filepath.Join(f.homeClone, ".git", "config"))
	f.logs = testsupport.CaptureLog(t)
	return f
}

func (f *extraClonesFixture) clones(t *testing.T, repos ...string) *ExtraRepoClones {
	t.Helper()
	names := []RepoName{mustParseRepoName(t, "github.com/acme/api")}
	for _, repo := range repos {
		names = append(names, mustParseRepoName(t, "github.com/"+repo))
	}
	clones := NewExtraRepoClones(f.homeClone, names)
	if clones == nil {
		t.Fatalf("NewExtraRepoClones gave nothing for %v:\n%s", repos, f.logs.String())
	}
	clones.diskUsedPercent = func(string) (int, error) { return 50, nil }
	// Each look at the time is an hour on, past any wait after a failed clone.
	clock := time.Unix(0, 0)
	clones.now = func() time.Time {
		clock = clock.Add(time.Hour)
		return clock
	}
	return clones
}

func (f *extraClonesFixture) isClone(t *testing.T, repo string) bool {
	t.Helper()
	clone := filepath.Join(f.ownerDir, repo)
	isClone, err := clients.IsCloneOf(clone, "https://github.com/acme/"+repo+".git")
	return err == nil && isClone && pathExists(filepath.Join(clone, ".git", "HEAD"))
}

func (f *extraClonesFixture) logLines(text string) int {
	return strings.Count(f.logs.String(), text)
}

func TestExtraRepoClones_ClonesReposTwoToFiveNextToTheHomeClone(t *testing.T) {
	f := newExtraClonesFixture(t, "acme/web", "acme/cli", "acme/docs", "acme/site")

	f.clones(t, "acme/web", "acme/cli", "acme/docs", "acme/site").MakeMissing()

	for _, repo := range []string{"web", "cli", "docs", "site"} {
		if !f.isClone(t, repo) {
			t.Errorf("acme/%s has no clone in %s:\n%s", repo, f.ownerDir, f.logs.String())
		}
		if pathExists(filepath.Join(f.ownerDir, "."+repo+"+nairid-clone")) {
			t.Errorf("acme/%s left its temporary folder", repo)
		}
	}
	if got := readFile(t, filepath.Join(f.homeClone, ".git", "config")); got != f.homeConfig {
		t.Errorf("the home clone's config changed:\n%s\nwant\n%s", got, f.homeConfig)
	}
	if strings.Contains(f.logs.String(), "acme/api") {
		t.Errorf("the home clone was looked at:\n%s", f.logs.String())
	}
}

func TestNewExtraRepoClones_AnAgentWithOneRepoGetsNoGitCallAndNoLogLine(t *testing.T) {
	f := newExtraClonesFixture(t, "acme/web")

	for _, repos := range [][]RepoName{nil, {mustParseRepoName(t, "github.com/acme/api")}} {
		if clones := NewExtraRepoClones(f.homeClone, repos); clones != nil {
			t.Errorf("an agent with the repos %v got clones to make", repos)
		}
	}

	if calls := f.fake.GitArgs(); len(calls) != 0 || f.fake.SudoCalls() != "" {
		t.Errorf("an agent with one repo ran git %v", calls)
	}
	if f.logs.String() != "" {
		t.Errorf("an agent with one repo logged:\n%s", f.logs.String())
	}
}

func TestNewExtraRepoClones_ClonesOnlyAsTheAgentUserAndOnlyNextToTheHostedHomeClone(t *testing.T) {
	f := newExtraClonesFixture(t, "acme/web")
	repos := []RepoName{mustParseRepoName(t, "github.com/acme/api"), mustParseRepoName(t, "github.com/acme/web")}
	elsewhere := filepath.Join(filepath.Dir(f.ownerDir), "other", "api")

	notInOwnerDir := "its home clone is not in " + f.ownerDir
	for _, tc := range []struct{ why, homeClone, logged string }{
		{"no agent user", f.homeClone, "nairid clones only as the agent user, and none is set"},
		{"a home clone in another folder", elsewhere, notInOwnerDir},
		{"a home clone under another owner", filepath.Join(filepath.Dir(f.ownerDir), "Acme", "api"), notInOwnerDir},
		{"a home clone in another user's home", filepath.Join(agentHomesDir, "ccagent", "repos", "acme", "api"),
			notInOwnerDir},
	} {
		t.Run(tc.why, func(t *testing.T) {
			if tc.why == "no agent user" {
				t.Setenv("AGENT_EXEC_USER", "")
			}
			before := len(f.logs.String())

			if clones := NewExtraRepoClones(tc.homeClone, repos); clones != nil {
				t.Error("got clones to make, want none")
			}
			logged := f.logs.String()[before:]
			if strings.Count(logged, "\n") != 1 || !strings.Contains(logged, tc.logged) {
				t.Errorf("logged %q, want one line saying %q", logged, tc.logged)
			}
		})
	}
	if calls := f.fake.GitArgs(); len(calls) != 0 {
		t.Errorf("git ran %v", calls)
	}
}

func TestNewExtraRepoClones_ClonesOnlyReposOfTheHomeReposOwner(t *testing.T) {
	f := newExtraClonesFixture(t, "acme/web")
	repos := []RepoName{
		mustParseRepoName(t, "github.com/acme/api"),
		mustParseRepoName(t, "github.com/acme/web"),
		mustParseRepoName(t, "github.com/other/web"),
	}

	if clones := NewExtraRepoClones(f.homeClone, repos); clones != nil {
		t.Error("got clones to make for repos of two owners")
	}
	if got := f.logLines("one has another owner than acme"); got != 1 {
		t.Errorf("logged it %d times, want once:\n%s", got, f.logs.String())
	}
}

// One owner spelled two ways is refused here as the repo list refuses it: on a Mac both are one folder.
func TestNewExtraRepoClones_RefusesOneOwnerSpelledTwoWaysAsTheRepoListDoes(t *testing.T) {
	f := newExtraClonesFixture(t, "ACME/web")
	repos := []RepoName{mustParseRepoName(t, "github.com/acme/api"), mustParseRepoName(t, "github.com/ACME/web")}

	if clones := NewExtraRepoClones(f.homeClone, repos); clones != nil {
		t.Error("got clones to make")
	}
	if f.logLines("spell one owner in two ways") != 1 || len(f.fake.GitArgs()) != 0 {
		t.Errorf("want one log line and no git call:\n%s", f.logs.String())
	}
}

func TestExtraRepoClones_RunsEveryCommandAsTheAgentUserWithNoLoginInSight(t *testing.T) {
	f := newExtraClonesFixture(t, "acme/web")
	writeFileIn(t, filepath.Join(f.ownerDir, "old", "notes.txt"), "kept")
	clones := f.clones(t, "acme/web", "acme/gone")

	clones.MakeMissing()
	clones.MakeMissing()

	if !f.isClone(t, "web") {
		t.Fatalf("acme/web was not cloned:\n%s", f.logs.String())
	}
	if strings.Contains(f.fake.SudoCalls(), extraClonesTestLogin) {
		t.Error("the login is in a command line given to sudo")
	}
	for _, command := range []string{"clone --quiet", "ls -Ap"} {
		if !strings.Contains(f.fake.SudoCalls(), command) {
			t.Errorf("%s did not run through sudo", command)
		}
	}
	for i, env := range f.fake.GitEnv() {
		args := f.fake.GitArgs()[i]
		if strings.HasPrefix(args, "config --global --get user.") {
			continue // nairid's own identity, which every repo command reads once, from /
		}
		if !strings.HasPrefix(env, "HOME=/home/agentrunner ") {
			t.Errorf("git %q ran as nairid's own user (%s)", args, env)
		}
		if strings.Contains(args, extraClonesTestLogin) {
			t.Errorf("the login is in git's command line: %q", args)
		}
		if wantLogin := strings.Contains(args, " clone "); strings.Contains(env, extraClonesTestLogin) != wantLogin {
			t.Errorf("git %q ran with %q: only a clone gets the login, in its env", args, env)
		}
	}
	if strings.Contains(f.logs.String(), extraClonesTestLogin) {
		t.Errorf("the login is in the log:\n%s", f.logs.String())
	}
	for _, dir := range []string{agentHomesDir, os.Getenv("HOME")} {
		if files := testsupport.FilesHolding(t, dir, extraClonesTestLogin); len(files) > 0 {
			t.Errorf("the login is saved in %v", files)
		}
	}
}

func TestExtraRepoClones_KeepsAFolderThatIsNotItsCloneAndSaysSoOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		put  func(t *testing.T, f *extraClonesFixture, web string) string
	}{
		{"a link", func(t *testing.T, f *extraClonesFixture, web string) string {
			if err := os.Symlink(f.homeClone, web); err != nil {
				t.Fatal(err)
			}
			return "is a link"
		}},
		{"a file", func(t *testing.T, f *extraClonesFixture, web string) string {
			writeFileIn(t, web, "work")
			return "is not a folder"
		}},
		{"a folder that is not a repo", func(t *testing.T, f *extraClonesFixture, web string) string {
			writeFileIn(t, filepath.Join(web, "work.txt"), "work")
			return "is not a clone"
		}},
		{"a clone of another repo", func(t *testing.T, f *extraClonesFixture, web string) string {
			f.fake.Git(t, f.ownerDir, "clone", "-q", f.fake.MakeRemote(t, "acme/other"), web)
			f.fake.Git(t, web, "remote", "set-url", "origin", "https://github.com/acme/other.git")
			return "is not a clone"
		}},
		{"another repo saved with a login in its address", func(t *testing.T, f *extraClonesFixture, web string) string {
			f.fake.Git(t, f.ownerDir, "clone", "-q", f.homeClone, web)
			f.fake.Git(t, web, "remote", "set-url", "origin",
				"https://x-access-token:CCASECRET_GH_TOKEN@github.com/acme/api.git")
			return "is not a clone"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newExtraClonesFixture(t, "acme/web")
			web := filepath.Join(f.ownerDir, "web")
			why := tc.put(t, f, web)
			before := snapshot(t, web)
			clones := f.clones(t, "acme/web")

			clones.MakeMissing()
			clones.MakeMissing()

			if after := snapshot(t, web); after != before {
				t.Errorf("the folder changed:\n%s\nwant\n%s", after, before)
			}
			if got := f.logLines("Not cloning acme/web: " + web + " " + why); got != 1 {
				t.Errorf("logged it %d times, want once:\n%s", got, f.logs.String())
			}
			for _, args := range f.fake.GitArgs() {
				if strings.Contains(args, " clone ") {
					t.Errorf("git cloned with %q there", args)
				}
			}
		})
	}
}

// snapshot is what a folder holds, with its links, for a before and after.
func snapshot(t *testing.T, root string) string {
	t.Helper()
	var entries []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		entry := path + " " + info.Mode().String()
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, _ := os.Readlink(path)
			entry += " -> " + target
		case info.Mode().IsRegular():
			entry += " " + readFile(t, path)
		}
		entries = append(entries, entry)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(entries, "\n")
}

// A link planted where the clones go, after the start, sends no clone through it.
func TestExtraRepoClones_ClonesNothingThroughALinkedOwnerFolder(t *testing.T) {
	f := newExtraClonesFixture(t, "acme/web")
	clones := f.clones(t, "acme/web")
	elsewhere := t.TempDir()
	writeFileIn(t, filepath.Join(elsewhere, "api", "keep.txt"), "kept")
	moved := f.ownerDir + "-moved"
	if err := os.Rename(f.ownerDir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, f.ownerDir); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, elsewhere)

	clones.MakeMissing()
	clones.MakeMissing()

	if after := snapshot(t, elsewhere); after != before {
		t.Errorf("the folder behind the link changed:\n%s\nwant\n%s", after, before)
	}
	if got := f.logLines(f.ownerDir + " is not a plain folder"); got != 1 {
		t.Errorf("logged it %d times, want once:\n%s", got, f.logs.String())
	}
	if calls := f.fake.GitArgs(); len(calls) != 0 || f.fake.SudoCalls() != "" {
		t.Errorf("git ran %v", calls)
	}
}

func TestExtraRepoClones_FinishesAHalfMadeClone(t *testing.T) {
	f := newExtraClonesFixture(t, "acme/web")
	writeFileIn(t, filepath.Join(f.ownerDir, ".web+nairid-clone", ".git", "HEAD"), "half")

	f.clones(t, "acme/web").MakeMissing()

	if !f.isClone(t, "web") || pathExists(filepath.Join(f.ownerDir, ".web+nairid-clone")) {
		t.Errorf("the half-made clone was not made again:\n%s", f.logs.String())
	}
}

func TestExtraRepoClones_ChecksTheDiskBeforeEachClone(t *testing.T) {
	f := newExtraClonesFixture(t, "acme/web", "acme/cli")
	clones := f.clones(t, "acme/web", "acme/cli")
	checks := 0
	clones.diskUsedPercent = func(path string) (int, error) {
		checks++
		if path != f.ownerDir {
			t.Errorf("the disk check looked at %s, want %s", path, f.ownerDir)
		}
		if checks == 2 {
			return 95, nil
		}
		return 50, nil
	}

	clones.MakeMissing()

	if !f.isClone(t, "web") || pathExists(filepath.Join(f.ownerDir, "cli")) {
		t.Fatalf("want acme/web cloned and acme/cli held back:\n%s", f.logs.String())
	}
	if f.logLines("Not cloning acme/cli now: the disk is 95% full") != 1 {
		t.Errorf("the log does not say that acme/cli was held back:\n%s", f.logs.String())
	}

	clones.MakeMissing()

	if !f.isClone(t, "cli") || checks != 3 {
		t.Errorf("acme/cli was not cloned at the next try after a third disk check (%d checks):\n%s",
			checks, f.logs.String())
	}
}

func TestExtraRepoClones_AFailedCloneIsTriedAgainAndStopsNoOther(t *testing.T) {
	f := newExtraClonesFixture(t, "acme/cli")
	clones := f.clones(t, "acme/web", "acme/cli")

	clones.MakeMissing()

	if pathExists(filepath.Join(f.ownerDir, "web")) || !f.isClone(t, "cli") {
		t.Fatalf("want acme/web missing and acme/cli cloned:\n%s", f.logs.String())
	}
	if f.logLines("Failed to clone acme/web, it is tried again at the next job") != 1 {
		t.Errorf("the log does not say that acme/web failed:\n%s", f.logs.String())
	}

	f.fake.MakeRemote(t, "acme/web")
	clones.MakeMissing()

	if !f.isClone(t, "web") {
		t.Errorf("acme/web was not cloned at the next try:\n%s", f.logs.String())
	}
}

func TestExtraRepoClones_BacksOffAfterThreeFailuresInARow(t *testing.T) {
	f := newExtraClonesFixture(t, "acme/cli")
	clones := f.clones(t, "acme/web", "acme/cli")

	for range 5 {
		clones.MakeMissing()
	}

	if got := cloneCalls(f); got != 4 {
		t.Errorf("git cloned %d times, want 3 tries of acme/web and one clone of acme/cli", got)
	}
	if f.logLines("Failed to clone acme/web, it is tried again at the next job") != 2 ||
		f.logLines("Failed to clone acme/web 3 times in a row, it is tried again only after nairid restarts") != 1 {
		t.Errorf("want two failures and one back-off in the log:\n%s", f.logs.String())
	}
	if !f.isClone(t, "cli") {
		t.Errorf("acme/cli was not cloned:\n%s", f.logs.String())
	}
}

// A clone cut off hard, as when nairid stops, leaves its half-made folder. It is removed before the disk check,
// so a full disk cannot keep it.
func TestExtraRepoClones_RemovesAHalfMadeCloneAlsoOnAFullDisk(t *testing.T) {
	f := newExtraClonesFixture(t, "acme/web")
	temp := filepath.Join(f.ownerDir, ".web+nairid-clone")
	writeFileIn(t, filepath.Join(temp, ".git", "objects", "pack"), "half")
	clones := f.clones(t, "acme/web")
	clones.diskUsedPercent = func(string) (int, error) { return 96, nil }

	clones.MakeMissing()

	if pathExists(temp) {
		t.Errorf("the half-made clone is still there:\n%s", f.logs.String())
	}
	if cloneCalls(f) != 0 || f.logLines("Not cloning acme/web now: the disk is 96% full") != 1 {
		t.Errorf("want the clone held back by the disk:\n%s", f.logs.String())
	}
}

func TestExtraRepoClones_TryInBackgroundNeverWaitsAndRunsOnePassAtATime(t *testing.T) {
	f := newExtraClonesFixture(t, "acme/web")
	gates := t.TempDir()
	began, release := filepath.Join(gates, "began"), filepath.Join(gates, "release")
	gate := filepath.Join(t.TempDir(), "git")
	script := "#!/bin/sh\ncase \" $* \" in *\" clone \"*) touch " + began + "; while [ ! -e " + release +
		" ]; do sleep 0.05; done;; esac\nexec " + f.fake.GitPath() + " \"$@\"\n"
	testsupport.WriteScript(t, gate, script)
	t.Setenv("PATH", filepath.Dir(gate)+string(os.PathListSeparator)+os.Getenv("PATH"))
	clones := f.clones(t, "acme/web")

	clones.TryInBackground()
	waitFor(t, func() bool { return pathExists(began) })
	started := time.Now()
	clones.TryInBackground()
	clones.TryInBackground()
	if took := time.Since(started); took > 2*time.Second {
		t.Errorf("the tries waited %s for a clone", took)
	}

	writeFileIn(t, release, "")
	clones.background.Wait()

	if !f.isClone(t, "web") || cloneCalls(f) != 1 {
		t.Errorf("want one clone of acme/web, got %d:\n%s", cloneCalls(f), f.logs.String())
	}
}

// A new job asks for a pass and at once reads the state, which takes the lock for a moment.
func TestExtraRepoClones_TryInBackgroundIsNotDroppedWhileTheLockIsTaken(t *testing.T) {
	f := newExtraClonesFixture(t, "acme/web")
	clones := f.clones(t, "acme/web")

	clones.mu.Lock()
	clones.TryInBackground()
	time.Sleep(100 * time.Millisecond) // the pass reaches the lock while it is taken
	clones.mu.Unlock()
	clones.background.Wait()

	if !f.isClone(t, "web") {
		t.Errorf("the pass asked for while the lock was taken made no clone:\n%s", f.logs.String())
	}
}

// A held job asks for a pass every few seconds: a failed clone waits a minute, then five, before the next try.
func TestExtraRepoClones_WaitsBeforeTryingAFailedCloneAgain(t *testing.T) {
	f := newExtraClonesFixture(t)
	clones := f.clones(t, "acme/missing")
	clock := time.Unix(0, 0)
	clones.now = func() time.Time { return clock }
	passAt := func(after time.Duration, wantCalls int) {
		t.Helper()
		clock = clock.Add(after)
		clones.MakeMissing()
		if got := cloneCalls(f); got != wantCalls {
			t.Fatalf("after %s more, git clone ran %d times, want %d:\n%s", after, got, wantCalls, f.logs.String())
		}
	}

	passAt(0, 1)
	passAt(15*time.Second, 1)
	passAt(44*time.Second, 1)
	if got := clones.State(); got != ClonesBeingMade {
		t.Errorf("while the clone waits the state is %v, want being made", got)
	}
	passAt(time.Second, 2)
	passAt(5*time.Minute-time.Second, 2)
	passAt(time.Second, 3)
	if got := clones.State(); got != ClonesNotMade {
		t.Errorf("after three failed clones the state is %v, want not made", got)
	}
	passAt(time.Hour, 3)
	if got := f.logLines("it is tried again at the next job after 1m0s"); got != 1 {
		t.Errorf("logged the first wait %d times, want once:\n%s", got, f.logs.String())
	}
}

func cloneCalls(f *extraClonesFixture) int {
	calls := 0
	for _, args := range f.fake.GitArgs() {
		if strings.Contains(args, " clone ") {
			calls++
		}
	}
	return calls
}

func waitFor(t *testing.T, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting")
		}
	}
}

func TestExtraRepoClones_KeepsTheCloneOfARepoTakenOffTheListAndSaysSoOnce(t *testing.T) {
	f := newExtraClonesFixture(t, "acme/web", "acme/cli")
	f.clones(t, "acme/web", "acme/cli").MakeMissing()
	writeFileIn(t, filepath.Join(f.ownerDir, "cli", "work.txt"), "not committed")
	before := snapshot(t, filepath.Join(f.ownerDir, "cli"))
	clones := f.clones(t, "acme/web")

	clones.MakeMissing()
	clones.MakeMissing()

	if after := snapshot(t, filepath.Join(f.ownerDir, "cli")); after != before {
		t.Errorf("the clone of acme/cli changed:\n%s\nwant\n%s", after, before)
	}
	if got := f.logLines("1 folders in " + f.ownerDir + " are not repos of this agent now"); got != 1 {
		t.Errorf("logged it %d times, want once:\n%s", got, f.logs.String())
	}
}
