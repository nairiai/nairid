//go:build !windows

package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nairid/clients"
	"nairid/core/env"
	"nairid/internal/testsupport"
	"nairid/models"
	"nairid/usecases"
)

// startHostedWithHomeRepo is startWithHomeRepo for a hosted agent.
func startHostedWithHomeRepo(t *testing.T, repoFlag string) (*usecases.GitUseCase, error) {
	t.Helper()
	repoContext, err := resolveRepositoryContext(repoFlag, clients.NewGitClient())
	if err != nil {
		t.Fatal(err)
	}
	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return repoContext.RepoPath })
	repoIdentifier, _ := gitClient.GetRepositoryIdentifier()
	homeRepo := readHomeRepo(gitClient)
	appState := models.NewAppState("agent", filepath.Join(t.TempDir(), "state.json"))
	appState.SetRepositoryContext(repoContext)
	gitUseCase := usecases.NewGitUseCase(gitClient, appState)
	gitUseCase.SetNamespace(env.SanitizeNamespace(repoIdentifier))
	gitUseCase.SetHomeRepo(homeRepo)
	gitUseCase.SetHosted(true)
	gitUseCase.GithubTokenUpdateHook()
	return gitUseCase, gitUseCase.ValidateGitEnvironment()
}

// On a hosted agent glab's login is a stand-in that only the secret proxy fills, and only on merge request paths:
// the start never asks glab for it, never warns about it, and lets glab look up merge requests once it is there.
func TestAHostedGitLabStartNeverChecksTheGlabLogin(t *testing.T) {
	for _, c := range []struct {
		name, script string
		canLookUp    bool
	}{
		{"glab installed", glabLoggedOut, true},
		{"glab not installed", glabNotInstalled, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, parent := repoFlagsTest(t)
			repo := g.repo(t, filepath.Join(parent, "api"), "https://gitlab.com/acme/api.git")
			ghCalls := fakeCLI(t, "gh", ghNotInstalled)
			glabCalls := fakeCLI(t, "glab", c.script)
			logs := testsupport.CaptureLog(t)

			gitUseCase, err := startHostedWithHomeRepo(t, repo)
			if err != nil {
				t.Fatalf("the start stopped: %v", err)
			}
			if calls := ghCalls(); len(calls) != 0 {
				t.Errorf("gh was asked: %q", calls)
			}
			if calls := glabCalls(); !slices.Equal(calls, []string{"--version"}) {
				t.Errorf("glab was asked %q, want only --version", calls)
			}
			if strings.Contains(logs.String(), "not logged in") {
				t.Errorf("the start warned about the login:\n%s", logs.String())
			}
			warned := strings.Contains(logs.String(), "The repo is on GitLab and nairid goes on without glab")
			if warned == c.canLookUp {
				t.Errorf("warned about glab: %v, with glab installed: %v\n%s", warned, c.canLookUp, logs.String())
			}
			if gitUseCase.GlabCanLookUp() != c.canLookUp {
				t.Errorf("glab can look up: %v, want %v", gitUseCase.GlabCanLookUp(), c.canLookUp)
			}
			if gitUseCase.GlabUsable() {
				t.Error("glab is usable for the rules of a hosted agent")
			}
		})
	}
}

// A self-hosted agent looks merge requests up only with a glab that is installed and logged in.
func TestASelfHostedGitLabStartLooksUpOnlyWithGlabLoggedIn(t *testing.T) {
	for _, c := range []struct {
		name, script string
		canLookUp    bool
	}{
		{"glab logged in", glabLoggedIn, true},
		{"glab not logged in", glabLoggedOut, false},
		{"glab not installed", glabNotInstalled, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, parent := repoFlagsTest(t)
			repo := g.repo(t, filepath.Join(parent, "api"), "https://gitlab.com/acme/api.git")
			fakeCLI(t, "gh", ghNotInstalled)
			fakeCLI(t, "glab", c.script)

			gitUseCase, _, err := startWithHomeRepo(t, repo)
			if err != nil {
				t.Fatalf("the start stopped: %v", err)
			}
			if gitUseCase.GlabCanLookUp() != c.canLookUp {
				t.Errorf("glab can look up: %v, want %v", gitUseCase.GlabCanLookUp(), c.canLookUp)
			}
		})
	}
}

// The start check runs in main, after NewCmdRunner, so the agent's kind must be set there.
func TestNewCmdRunner_SaysWhetherTheAgentIsHosted(t *testing.T) {
	positions := callPositions(t, "NewCmdRunner")
	checkCallOrder(t, "NewCmdRunner", positions, "SetHomeRepo", "SetHosted")
}
