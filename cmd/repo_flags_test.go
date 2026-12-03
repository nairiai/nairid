//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nairid/clients"
	"nairid/internal/testsupport"
	"nairid/models"
	"nairid/usecases"
)

// recordingGit is a git first on PATH that writes the folder it runs in and its arguments, never its
// environment, then runs the real git with no system or user config. https://github.com/<owner>/<repo>.git and
// https://gitlab.com/<owner>/<repo>.git read from local bare repos, and only the file transport is allowed, so
// nothing leaves this machine.
type recordingGit struct {
	calls   string
	remotes string
	realGit string
}

func installRecordingGit(t *testing.T) *recordingGit {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	g := &recordingGit{calls: filepath.Join(dir, "calls.log"), remotes: filepath.Join(dir, "remotes"), realGit: realGit}
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	var rewrites []string
	for _, host := range []string{"github.com", "gitlab.com"} {
		rewrites = append(rewrites, "-c", shellQuoted("url.file://"+filepath.Join(g.remotes, host)+"/.insteadOf=https://"+host+"/"))
	}
	// git remote get-url shows a rewritten address, so it alone runs without the rewrites.
	script := "#!/bin/sh\nprintf '%s: %s\\n' \"$(pwd -P)\" \"$*\" >> " + shellQuoted(g.calls) + "\n" +
		"export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ALLOW_PROTOCOL=file\n" +
		"[ \"$1 $2\" = 'remote get-url' ] && exec " + shellQuoted(realGit) + " \"$@\"\n" +
		"exec " + shellQuoted(realGit) + " " + strings.Join(rewrites, " ") + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return g
}

func shellQuoted(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// run runs the real git in dir, unrecorded, and fails the test if git fails.
func (g *recordingGit) run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command(g.realGit, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_ALLOW_PROTOCOL=file",
		"GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test", "GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@test")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// repo makes a folder in parent that is a clone of https://<host>/<name>.git, whose bare repo has one commit on
// main, and returns its path with no link in it.
func (g *recordingGit) repo(t *testing.T, parent, host, name string) string {
	t.Helper()
	remote := filepath.Join(g.remotes, host, name+".git")
	if err := os.MkdirAll(remote, 0o755); err != nil {
		t.Fatal(err)
	}
	g.run(t, remote, "init", "-q", "--bare", "-b", "main")
	dir := filepath.Join(parent, strings.ReplaceAll(name, "/", "-"))
	g.run(t, parent, "init", "-q", "-b", "main", dir)
	g.run(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	g.run(t, dir, "push", "-q", remote, "main")
	g.run(t, dir, "remote", "add", "origin", "https://"+host+"/"+name+".git")
	return dir
}

// recorded is every git call since the last one, as "<folder>: <arguments>".
func (g *recordingGit) recorded(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(g.calls)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(g.calls); err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// repoFlagsTest isolates a start from this machine: no git config, no repo mode left over, a fake gh, a home
// folder of its own, and nairid started in an empty folder. It returns the folder the repos go in.
func repoFlagsTest(t *testing.T) (*recordingGit, string) {
	t.Helper()
	isolateRepoContextTest(t, "")
	g := installRecordingGit(t)
	testsupport.InstallFakeCLI(t, "gh")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("HOME", t.TempDir())
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	return g, parent
}

// homeRepoChecks runs the checks nairid runs on the home repo at start, in their order: the repo context and
// identifier in NewCmdRunner, then the git checks in main.
func homeRepoChecks(t *testing.T, repoFlag string) (*models.RepositoryContext, error) {
	t.Helper()
	repoContext, err := resolveRepositoryContext(repoFlag, clients.NewGitClient())
	if err != nil {
		t.Fatal(err)
	}
	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return repoContext.RepoPath })
	if _, err := gitClient.GetRepositoryIdentifier(); err != nil {
		t.Fatal(err)
	}
	appState := models.NewAppState("agent", filepath.Join(t.TempDir(), "state.json"))
	appState.SetRepositoryContext(repoContext)
	gitUseCase := usecases.NewGitUseCase(gitClient, nil, appState)
	gitUseCase.GithubTokenUpdateHook()
	err = gitUseCase.ValidateGitEnvironment()
	return appState.GetRepositoryContext(), err
}

// The git calls of a start with one --repo, recorded on the code before --repo could be given several times. A
// repo that is not on github.com starts.
func TestOneRepoFlag_StartRunsTheSameGitAsBefore(t *testing.T) {
	g, parent := repoFlagsTest(t)
	home := g.repo(t, parent, "gitlab.com", "acme/api")

	repoContext, err := homeRepoChecks(t, home)

	if err != nil {
		t.Fatalf("a start with one --repo on gitlab.com should pass its checks: %v", err)
	}
	if repoContext.RepositoryIdentifier != "gitlab.com/acme/api" {
		t.Errorf("the agent is named %q, want gitlab.com/acme/api", repoContext.RepositoryIdentifier)
	}
	want := []string{
		home + ": remote get-url origin",
		home + ": rev-parse --git-dir",
		home + ": rev-parse --show-toplevel",
		home + ": remote -v",
		home + ": remote get-url origin",
		home + ": ls-remote origin HEAD",
		home + ": remote get-url origin",
	}
	if got := g.recorded(t); !slices.Equal(got, want) {
		t.Errorf("git calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
