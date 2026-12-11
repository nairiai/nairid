//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nairid/clients"
	"nairid/core/env"
	"nairid/internal/testsupport"
	"nairid/models"
	"nairid/usecases"
)

// startWithHomeRepo runs what nairid runs on the home repo at start, in its order: in NewCmdRunner the repo
// context, the name and the origin read once, then in main the GitHub token step and the git checks. It gives
// the error of those checks.
func startWithHomeRepo(t *testing.T, repoFlag string) (*usecases.GitUseCase, *models.AppState, error) {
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
	gitUseCase.GithubTokenUpdateHook()
	return gitUseCase, appState, gitUseCase.ValidateGitEnvironment()
}

// fakeCLI puts a fake name first on PATH that writes the arguments of each run on a line, leaving out every
// argument of the form NAME=value, and then runs script. The func it returns reads those lines.
func fakeCLI(t *testing.T, name, script string) func() []string {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	testsupport.WriteScript(t, filepath.Join(dir, name), "#!/bin/sh\n"+
		"recorded=''\nfor arg in \"$@\"; do case \"$arg\" in [A-Za-z_]*=*) ;; *) recorded=\"$recorded $arg\" ;; esac; done\n"+
		"printf '%s\\n' \"${recorded# }\" >> "+shellQuoted(calls)+"\n"+script)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() []string {
		data, err := os.ReadFile(calls)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
}

const (
	ghNotInstalled = "echo 'gh: not installed'\nexit 1\n"
	ghLoggedOut    = "[ \"$1\" = --version ] && exit 0\necho 'You are not logged into any GitHub hosts'\nexit 1\n"
	glabLoggedIn   = "exit 0\n"
)

// folderWithOrigin makes a git repository with one commit whose origin is address.
func folderWithOrigin(t *testing.T, address string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "base"}, {"remote", "add", "origin", address},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test", "GIT_COMMITTER_NAME=test",
			"GIT_COMMITTER_EMAIL=test@test")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func originOf(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("git", "remote", "get-url", "origin")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// Every repo that is not on GitLab, a company's own GitHub server and an address the reader refuses included,
// still needs gh at start, and the start stops with the same message as before.
var reposNotOnGitLab = []string{
	"https://github.com/acme/api.git",
	"git@github.com:acme/api.git",
	"https://x-access-token:FAKE_TOKEN@github.com/acme/api.git",
	"https://github.acme.com/acme/api.git",
	"https://github.example.com:8443/acme/api.git",
	"https://gitlab.com.evil.com/group/project.git",
	"https://gitlab.example.com/group/project.git",
	"https://gitlab.com:8443/group/project.git",
	"https://gitlab.com/group/proj%20ect.git",
	"https://gitlab.com/project.git",
}

func TestARepoNotOnGitLabStillStopsTheStartWithoutGh(t *testing.T) {
	for _, address := range reposNotOnGitLab {
		for _, gh := range []struct{ name, script, want string }{
			{"gh not installed", ghNotInstalled,
				"GitHub CLI (gh) must be installed and configured: github cli (gh) not found: exit status 1\nOutput: gh: not installed\n"},
			{"gh not logged in", ghLoggedOut,
				"GitHub CLI (gh) must be installed and configured: github cli not authenticated (run 'gh auth login'): exit status 1\n" +
					"Output: You are not logged into any GitHub hosts\n"},
		} {
			t.Run(address+", "+gh.name, func(t *testing.T) {
				isolateRepoContextTest(t, "")
				t.Setenv("GH_TOKEN", "")
				repo := folderWithOrigin(t, address)
				glabCalls := fakeCLI(t, "glab", glabLoggedIn)
				ghCalls := fakeCLI(t, "gh", gh.script)

				_, _, err := startWithHomeRepo(t, repo)
				if err == nil || err.Error() != gh.want {
					t.Errorf("the start stopped with %v, want %q", err, gh.want)
				}
				if len(ghCalls()) == 0 {
					t.Error("gh was not asked")
				}
				if calls := glabCalls(); len(calls) != 0 {
					t.Errorf("glab was asked: %q", calls)
				}
			})
		}
	}
}

func TestTheGitHubTokenStepRunsAsBeforeForARepoNotOnGitLab(t *testing.T) {
	for address, want := range map[string]string{
		"https://github.com/acme/api.git":                             "https://x-access-token:FAKE_TOKEN@github.com/acme/api.git",
		"git@github.com:acme/api.git":                                 "https://x-access-token:FAKE_TOKEN@github.com/acme/api.git",
		"https://github.com/acme/api%20x.git":                         "https://x-access-token:FAKE_TOKEN@github.com/acme/api%20x.git",
		"https://github.com/acme/api/extra.git":                       "https://github.com/acme/api/extra.git",
		"https://github.acme.com/acme/api.git":                        "https://github.acme.com/acme/api.git",
		"https://gitlab.com.evil.com/mirrors/github.com/acme/api.git": "https://x-access-token:FAKE_TOKEN@github.com/acme/api.git",
	} {
		t.Run(address, func(t *testing.T) {
			isolateRepoContextTest(t, "")
			t.Setenv("GH_TOKEN", "FAKE_TOKEN")
			repo := folderWithOrigin(t, address)
			fakeCLI(t, "gh", ghNotInstalled)

			_, _, _ = startWithHomeRepo(t, repo)
			if got := originOf(t, repo); got != want {
				t.Errorf("origin is %q, want %q", got, want)
			}
		})
	}
}
