//go:build !windows

package main

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nairid/clients"
	"nairid/internal/testsupport"
)

const (
	glabNotInstalled = "echo 'glab: not installed'\nexit 127\n"
	glabLoggedOut    = "[ \"$1\" = --version ] && exit 0\necho 'gitlab.com: not logged in'\nexit 1\n"
)

// gitLabOverSSH stands in for ssh to a GitLab host: git's SSH call for host:path reads the bare repo
// <remotes>/<host>/<path> on this machine. Nothing leaves the machine.
func gitLabOverSSH(t *testing.T, remotes string) {
	t.Helper()
	testsupport.PutFirstOnPath(t, "ssh", "#!/bin/sh\nhost=''\nlast=''\nfor arg in \"$@\"; do host=$last; last=$arg; done\n"+
		"path=${last#git-upload-pack \\'}\npath=${path%\\'}\n"+
		"exec git upload-pack "+shellQuoted(remotes)+"/\"${host#*@}\"/\"$path\"\n")
}

// sshGitLabRepo makes a clone whose origin is git@<host>:<path>.git, read over gitLabOverSSH.
func sshGitLabRepo(t *testing.T, host, path string) string {
	t.Helper()
	remotes := t.TempDir()
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	testsupport.RepoOnBareRemote(t, filepath.Join(remotes, host, path+".git"), repo)
	cmd := exec.Command("git", "remote", "set-url", "origin", "git@"+host+":"+path+".git")
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	gitLabOverSSH(t, remotes)
	return repo
}

func TestAGitLabRepoStartsWithoutGh(t *testing.T) {
	homes := map[string]func(t *testing.T) string{
		"a web address": func(t *testing.T) string {
			g, parent := repoFlagsTest(t)
			return g.repo(t, filepath.Join(parent, "api"), "https://gitlab.com/acme/api.git")
		},
		"an SSH address": func(t *testing.T) string {
			isolateRepoContextTest(t, "")
			return sshGitLabRepo(t, "gitlab.com", "acme/api")
		},
	}
	glabs := []struct {
		name, script string
		usable       bool
		calls        []string
	}{
		{"glab logged in", glabLoggedIn, true, []string{"--version", "auth status --hostname gitlab.com"}},
		{"glab not logged in", glabLoggedOut, false, []string{"--version", "auth status --hostname gitlab.com"}},
		{"glab not installed", glabNotInstalled, false, []string{"--version"}},
	}
	for home, makeHome := range homes {
		for _, glab := range glabs {
			t.Run(home+", "+glab.name, func(t *testing.T) {
				repo := makeHome(t)
				t.Setenv("GH_TOKEN", "")
				ghCalls := fakeCLI(t, "gh", ghNotInstalled)
				glabCalls := fakeCLI(t, "glab", glab.script)
				logs := testsupport.CaptureLog(t)

				gitUseCase, appState, err := startWithHomeRepo(t, repo)
				if err != nil {
					t.Fatalf("the start stopped: %v", err)
				}
				if calls := ghCalls(); len(calls) != 0 {
					t.Errorf("gh was asked: %q", calls)
				}
				if calls := glabCalls(); !slices.Equal(calls, glab.calls) {
					t.Errorf("glab was asked %q, want %q", calls, glab.calls)
				}
				if gitUseCase.GlabUsable() != glab.usable {
					t.Errorf("glab usable: %v, want %v", gitUseCase.GlabUsable(), glab.usable)
				}
				warned := strings.Contains(logs.String(), "The repo is on GitLab and nairid goes on without glab")
				if warned == glab.usable {
					t.Errorf("warned about glab: %v, with glab usable: %v\n%s", warned, glab.usable, logs.String())
				}
				if got := appState.GetRepositoryContext().RepositoryIdentifier; got != "gitlab.com/acme/api" {
					t.Errorf("the agent is named %q", got)
				}
				if home := gitUseCase.HomeRepo(); home != (clients.RepoAddress{Kind: clients.RepoKindGitLab, Host: "gitlab.com", Path: "acme/api"}) {
					t.Errorf("the home repo is %+v", home)
				}
			})
		}
	}
}

func TestAGitLabRepoOnTheHostOfNAIRI_GITLAB_HOSTAsksGlabForThatHost(t *testing.T) {
	isolateRepoContextTest(t, "")
	if err := clients.SetGitLabHost("gitlab.example.com"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = clients.SetGitLabHost("") })
	repo := sshGitLabRepo(t, "gitlab.example.com", "group/sub/project")
	ghCalls := fakeCLI(t, "gh", ghNotInstalled)
	glabCalls := fakeCLI(t, "glab", glabLoggedIn)

	gitUseCase, appState, err := startWithHomeRepo(t, repo)
	if err != nil {
		t.Fatalf("the start stopped: %v", err)
	}
	if calls := ghCalls(); len(calls) != 0 {
		t.Errorf("gh was asked: %q", calls)
	}
	if calls, want := glabCalls(), []string{"--version", "auth status --hostname gitlab.example.com"}; !slices.Equal(calls, want) {
		t.Errorf("glab was asked %q, want %q", calls, want)
	}
	if !gitUseCase.GlabUsable() {
		t.Error("glab is not usable")
	}
	if got := appState.GetRepositoryContext().RepositoryIdentifier; got != "gitlab.example.com/group/sub/project" {
		t.Errorf("the agent is named %q", got)
	}
}

func TestTheGitHubTokenStepLeavesAGitLabOriginAlone(t *testing.T) {
	isolateRepoContextTest(t, "")
	t.Setenv("GH_TOKEN", "FAKE_TOKEN")
	const address = "https://gitlab.com/mirrors/github.com/acme/api.git"
	repo := folderWithOrigin(t, address)
	fakeCLI(t, "glab", glabNotInstalled)

	gitUseCase, _, _ := startWithHomeRepo(t, repo)
	gitUseCase.GithubTokenUpdateHook()
	if got := originOf(t, repo); got != address {
		t.Errorf("origin is %q, want it left as %q", got, address)
	}
}

func TestAGlabThatHangsDoesNotHoldTheStart(t *testing.T) {
	g, parent := repoFlagsTest(t)
	repo := g.repo(t, filepath.Join(parent, "api"), "https://gitlab.com/acme/api.git")
	before := clients.GitLabCLITimeout
	clients.GitLabCLITimeout = 200 * time.Millisecond
	t.Cleanup(func() { clients.GitLabCLITimeout = before })
	fakeCLI(t, "glab", "[ \"$1\" = --version ] && exit 0\nexec sleep 30\n")

	started := time.Now()
	gitUseCase, _, err := startWithHomeRepo(t, repo)
	if err != nil {
		t.Fatalf("the start stopped: %v", err)
	}
	if gitUseCase.GlabUsable() {
		t.Error("a glab that did not answer is usable")
	}
	if took := time.Since(started); took > 10*time.Second {
		t.Errorf("the start waited %s for glab", took)
	}
}
