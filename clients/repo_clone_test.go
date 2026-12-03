//go:build !windows

package clients

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nairid/internal/testsupport"
)

const (
	testLogin    = "ghs_p31TestLoginNeverShown"
	webAddress   = "https://github.com/acme/web.git"
	webTempName  = ".web+nairid-clone"
	otherAddress = "https://github.com/acme/other.git"
)

// hostedCloneSetup is a hosted agent's owner folder, with a fake agent user and acme/web on the fake GitHub.
func hostedCloneSetup(t *testing.T, gitConfig ...string) (ownerDir string, fake *testsupport.FakeAgentUser) {
	t.Helper()
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	t.Setenv("AGENT_HTTP_PROXY", "")
	t.Setenv("GH_TOKEN", testLogin)
	stubGitIdentity(t, "nairi-ai", "agent@nairi.ai")
	fake = testsupport.InstallFakeAgentUser(t, gitConfig...)
	fake.MakeRemote(t, "acme/web")
	ownerDir = filepath.Join(resolvedTempDir(t), "repos", "acme")
	if err := os.MkdirAll(ownerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return ownerDir, fake
}

func TestCloneRepoAsAgentUser_TheLoginReachesGitOnlyThroughItsEnv(t *testing.T) {
	ownerDir, fake := hostedCloneSetup(t)
	logs := testsupport.CaptureLog(t)

	if err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress); err != nil {
		t.Fatalf("CloneRepoAsAgentUser: %v", err)
	}

	clone := filepath.Join(ownerDir, "web")
	if got := fake.Git(t, clone, "config", "--get", "remote.origin.url"); got != webAddress {
		t.Errorf("the clone's saved address is %q, want %q", got, webAddress)
	}
	if strings.Contains(fake.SudoCalls(), testLogin) {
		t.Error("the login is in sudo's command line, which every process list shows")
	}
	for _, args := range fake.GitArgs() {
		if strings.Contains(args, testLogin) {
			t.Errorf("the login is in git's command line: %q", args)
		}
	}
	if strings.Contains(logs.String(), testLogin) {
		t.Error("the login is in the log")
	}
	if files := testsupport.FilesHolding(t, ownerDir, testLogin); len(files) > 0 {
		t.Errorf("the login is saved in %v", files)
	}
	cloneCalls := 0
	for i, args := range fake.GitArgs() {
		if strings.Contains(args, " clone ") {
			cloneCalls++
			if env := fake.GitEnv()[i]; env != "HOME=/home/agentrunner GH_TOKEN="+testLogin {
				t.Errorf("the clone ran with %q, want the agent user's home and the login in its env", env)
			}
		}
	}
	if cloneCalls != 1 {
		t.Errorf("git clone ran %d times, want once", cloneCalls)
	}
}

// Every git command later run in the clone, by nairid or by the coding tool, gets the login from its own env,
// for github.com only, and before any helper of the agent user's own config.
func TestCloneRepoAsAgentUser_TheCloneAsksItsEnvForTheLoginToGitHubOnly(t *testing.T) {
	ownerDir, _ := hostedCloneSetup(t)
	if err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress); err != nil {
		t.Fatalf("CloneRepoAsAgentUser: %v", err)
	}
	userConfig := filepath.Join(resolvedTempDir(t), "gitconfig")
	helper := "[credential]\n\thelper = \"!printf 'username=someone\\\\npassword=from-user-config\\\\n'; :\"\n"
	if err := os.WriteFile(userConfig, []byte(helper), 0o644); err != nil {
		t.Fatal(err)
	}
	fill := func(host string) string {
		cmd := exec.Command("git", "credential", "fill")
		cmd.Dir = filepath.Join(ownerDir, "web")
		cmd.Env = append(os.Environ(), "GH_TOKEN=later-login", "GIT_CONFIG_GLOBAL="+userConfig, "GIT_TERMINAL_PROMPT=0")
		cmd.Stdin = strings.NewReader("protocol=https\nhost=" + host + "\n\n")
		out, _ := cmd.Output()
		return string(out)
	}

	if got := fill("github.com"); !strings.Contains(got, "username=x-access-token\npassword=later-login\n") {
		t.Errorf("git in the clone got %q from the credential helpers, want the login from its env", got)
	}
	if got := fill("evil.example"); got != "" {
		t.Errorf("git in the clone gives %q to another host, want nothing", got)
	}
}

func TestCloneRepoAsAgentUser_AFailureHoldsNoLoginAndLeavesNothing(t *testing.T) {
	ownerDir, _ := hostedCloneSetup(t)

	err := CloneRepoAsAgentUser(ownerDir, ".gone+nairid-clone", "gone", "https://github.com/acme/gone.git")

	if err == nil {
		t.Fatal("cloning a repo that is not there succeeded")
	}
	if strings.Contains(err.Error(), testLogin) {
		t.Errorf("the error holds the login: %v", err)
	}
	if entries, _ := os.ReadDir(ownerDir); len(entries) != 0 {
		t.Errorf("a failed clone left %v", entries)
	}
}

func TestCloneRepoAsAgentUser_RunsNoHook(t *testing.T) {
	template := resolvedTempDir(t)
	ran := filepath.Join(resolvedTempDir(t), "hook-ran")
	hook := "#!/bin/sh\ntouch " + ran + "\n"
	if err := os.MkdirAll(filepath.Join(template, "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(template, "hooks", "post-checkout"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	ownerDir, _ := hostedCloneSetup(t, "init.templateDir="+template)

	if err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress); err != nil {
		t.Fatalf("CloneRepoAsAgentUser: %v", err)
	}

	if exists(ran) {
		t.Error("a hook ran during the clone")
	}
}

func TestCloneRepoAsAgentUser_MakesAHalfMadeCloneAgain(t *testing.T) {
	ownerDir, _ := hostedCloneSetup(t)
	writeTestFile(t, filepath.Join(ownerDir, webTempName, ".git", "half"))

	if err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress); err != nil {
		t.Fatalf("CloneRepoAsAgentUser: %v", err)
	}

	if exists(filepath.Join(ownerDir, webTempName)) || exists(filepath.Join(ownerDir, "web", ".git", "half")) {
		t.Error("the half-made clone is still there")
	}
	if !exists(filepath.Join(ownerDir, "web", ".git", "HEAD")) {
		t.Error("the clone was not made again")
	}
}

func TestCloneRepoAsAgentUser_RemovesALinkPlantedAtItsTemporaryNameNotWhatItPointsTo(t *testing.T) {
	ownerDir, _ := hostedCloneSetup(t)
	kept := filepath.Join(resolvedTempDir(t), "keep.txt")
	writeTestFile(t, kept)
	if err := os.Symlink(filepath.Dir(kept), filepath.Join(ownerDir, webTempName)); err != nil {
		t.Fatal(err)
	}

	if err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress); err != nil {
		t.Fatalf("CloneRepoAsAgentUser: %v", err)
	}

	if entries, _ := os.ReadDir(filepath.Dir(kept)); len(entries) != 1 || !exists(kept) {
		t.Errorf("the folder behind the link holds %v, want only its own file", entries)
	}
	if !exists(filepath.Join(ownerDir, "web", ".git", "HEAD")) {
		t.Error("the clone was not made")
	}
}

// The clone takes its folder only while nothing is there, also when something comes there during the clone.
func TestCloneRepoAsAgentUser_NeverReplacesWhatIsThere(t *testing.T) {
	for _, put := range []string{"folder", "file", "link"} {
		t.Run(put, func(t *testing.T) {
			ownerDir, _ := hostedCloneSetup(t)
			target := filepath.Join(ownerDir, "web")
			kept := filepath.Join(resolvedTempDir(t), "keep.txt")
			writeTestFile(t, kept)
			switch put {
			case "folder":
				writeTestFile(t, filepath.Join(target, "work.txt"))
			case "file":
				writeTestFile(t, target)
			case "link":
				if err := os.Symlink(filepath.Dir(kept), target); err != nil {
					t.Fatal(err)
				}
			}

			if err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress); err == nil {
				t.Fatal("the clone succeeded with something in its folder")
			}

			if put == "folder" {
				if entries, _ := os.ReadDir(target); len(entries) != 1 {
					t.Errorf("the folder holds %v, want only its own file", entries)
				}
			}
			if entries, _ := os.ReadDir(filepath.Dir(kept)); len(entries) != 1 || !exists(kept) {
				t.Errorf("the folder behind the link holds %v, want only its own file", entries)
			}
			if exists(filepath.Join(ownerDir, webTempName)) {
				t.Error("the clone was left under its temporary name")
			}
		})
	}
}

func TestCloneRepoAsAgentUser_RefusesAFolderReachedThroughALink(t *testing.T) {
	ownerDir, _ := hostedCloneSetup(t)
	link := filepath.Join(resolvedTempDir(t), "acme")
	if err := os.Symlink(ownerDir, link); err != nil {
		t.Fatal(err)
	}

	if err := CloneRepoAsAgentUser(link, webTempName, "web", webAddress); err == nil {
		t.Error("the clone through a link succeeded")
	}
	if exists(filepath.Join(ownerDir, "web")) {
		t.Error("a clone was made behind the link")
	}
}

func TestCloneRepoAsAgentUser_EndsAtItsTimeout(t *testing.T) {
	ownerDir, _ := hostedCloneSetup(t)
	hangingGit := filepath.Join(resolvedTempDir(t), "git")
	script := "#!/bin/sh\ncase \" $* \" in *\" clone \"*) sleep 30;; esac\nexit 1\n"
	if err := os.WriteFile(hangingGit, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(hangingGit)+string(os.PathListSeparator)+os.Getenv("PATH"))
	originalTimeout, originalDelay := RepoCloneTimeout, FetchOriginWaitDelay
	RepoCloneTimeout, FetchOriginWaitDelay = 500*time.Millisecond, 500*time.Millisecond
	t.Cleanup(func() { RepoCloneTimeout, FetchOriginWaitDelay = originalTimeout, originalDelay })

	started := time.Now()
	err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress)

	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("err = %v, want a time-out", err)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("the clone ended after %s, want soon after its time-out", took)
	}
}

func TestCloneRepoAsAgentUser_OnlyAsTheAgentUser(t *testing.T) {
	ownerDir, fake := hostedCloneSetup(t)
	t.Setenv("AGENT_EXEC_USER", "")

	if err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress); err == nil {
		t.Error("the clone ran with no agent user")
	}
	if calls := fake.GitArgs(); len(calls) != 0 || fake.SudoCalls() != "" {
		t.Errorf("git ran %v with no agent user", calls)
	}
}

func TestIsCloneOf(t *testing.T) {
	ownerDir, fake := hostedCloneSetup(t)
	if err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress); err != nil {
		t.Fatalf("CloneRepoAsAgentUser: %v", err)
	}
	clone := filepath.Join(ownerDir, "web")
	plain := filepath.Join(clone, "docs")
	writeTestFile(t, filepath.Join(plain, "readme.txt"))
	notARepo := filepath.Join(resolvedTempDir(t), "web")
	writeTestFile(t, filepath.Join(notARepo, "work.txt"))
	callsBefore := len(fake.GitEnv())

	for _, tc := range []struct {
		dir, address string
		want         bool
	}{
		{clone, webAddress, true},
		{clone, otherAddress, false},
		{plain, webAddress, false},
		{notARepo, webAddress, false},
	} {
		if got, _ := IsCloneOf(tc.dir, tc.address); got != tc.want {
			t.Errorf("IsCloneOf(%s, %s) = %v, want %v", tc.dir, tc.address, got, tc.want)
		}
	}
	for _, env := range fake.GitEnv()[callsBefore:] {
		if !strings.HasPrefix(env, "HOME=/home/agentrunner ") || strings.Contains(env, testLogin) {
			t.Errorf("git looked with %q, want the agent user's home and no login", env)
		}
	}
}

func TestListRepoFolders_ListsFoldersOnly(t *testing.T) {
	ownerDir, _ := hostedCloneSetup(t)
	for _, folder := range []string{"api", "old", ".hidden"} {
		writeTestFile(t, filepath.Join(ownerDir, folder, "file.txt"))
	}
	writeTestFile(t, filepath.Join(ownerDir, "notes.txt"))
	if err := os.Symlink(filepath.Join(ownerDir, "old"), filepath.Join(ownerDir, "linked")); err != nil {
		t.Fatal(err)
	}

	folders, err := ListRepoFolders(ownerDir)

	slices.Sort(folders)
	if err != nil || strings.Join(folders, ",") != ".hidden,api,old" {
		t.Errorf("ListRepoFolders = %v, %v; want .hidden, api and old", folders, err)
	}
}
