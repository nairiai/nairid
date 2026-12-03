//go:build !windows

package usecases

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nairid/clients"
	"nairid/internal/testsupport"
	"nairid/models"
	"nairid/utils"
)

var fiveRepos = []string{"acme/api", "acme/web", "acme/cli", "acme/docs", "acme/site"}

// guardedJobFolders is an agent with repos, the first its home, whose job folders are made the way nairid
// makes them. commit makes a commit in a folder, and remoteMain says where main is on GitHub.
type guardedJobFolders struct {
	useCase    *GitUseCase
	folders    *AgentJobFolders
	clonePaths []string
	fake       *testsupport.FakeAgentUser // the agent user of a hosted agent
	commit     func(t *testing.T, dir string)
	remoteMain func(t *testing.T, clone string) string
}

// selfHostedJobFolders: each repo a clone of its own bare remote, as a customer's own machine has them.
func selfHostedJobFolders(t *testing.T, repos []string) *guardedJobFolders {
	t.Helper()
	git := isolatedGit(t)
	t.Setenv("AGENT_EXEC_USER", "")
	t.Setenv("HOME", t.TempDir())
	g := &guardedJobFolders{
		commit: func(t *testing.T, dir string) { git(dir, "commit", "-q", "--allow-empty", "-m", "agent work") },
		remoteMain: func(t *testing.T, clone string) string {
			return git(git(clone, "config", "--get", "remote.origin.url"), "rev-parse", "main")
		},
	}
	var agentRepos []AgentRepo
	for _, name := range repos {
		remote, clone := t.TempDir(), t.TempDir()
		git(remote, "init", "-q", "--bare", "-b", "main")
		git(clone, "init", "-q", "-b", "main")
		git(clone, "commit", "-q", "--allow-empty", "-m", "base")
		git(clone, "remote", "add", "origin", remote)
		git(clone, "push", "-q", "-u", "origin", "main")
		git(clone, "remote", "set-head", "origin", "main")
		g.clonePaths = append(g.clonePaths, clone)
		agentRepos = append(agentRepos, AgentRepo{Name: mustParseRepoName(t, "github.com/"+name), ClonePath: clone})
	}
	g.useCase = guardedUseCase(t, g.clonePaths[0])
	g.folders = g.useCase.NewAgentJobFolders(agentRepos, func() ClonesState { return ClonesReady })
	return g
}

// hostedJobFolders: the home clone where the hosted image clones it, the others cloned next to it by nairid,
// and every git, write and delete in them run as the agent user through the fake sudo.
func hostedJobFolders(t *testing.T, repos []string) *guardedJobFolders {
	t.Helper()
	f := newExtraClonesFixture(t, repos[1:]...)
	t.Cleanup(clients.SetAgentHomesDirForTest(agentHomesDir))
	t.Cleanup(utils.SetAgentHomesDirForTest(agentHomesDir))
	f.fake.Git(t, f.homeClone, "remote", "set-url", "origin", "https://github.com/acme/api.git")
	clones := f.clones(t, repos[1:]...)
	clones.MakeMissing()
	if clones.State() != ClonesReady {
		t.Fatalf("the clones were not made:\n%s", f.logs.String())
	}
	g := &guardedJobFolders{
		fake: f.fake,
		commit: func(t *testing.T, dir string) {
			f.fake.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "agent work")
		},
		remoteMain: func(t *testing.T, clone string) string {
			out, err := exec.Command(f.fake.GitPath(), "-C", clone, "ls-remote", "origin", "refs/heads/main").Output()
			if err != nil {
				t.Fatalf("ls-remote in %s: %v", clone, err)
			}
			return strings.TrimSpace(string(out))
		},
	}
	for _, repo := range clones.AgentRepos(f.homeClone) {
		g.clonePaths = append(g.clonePaths, repo.ClonePath)
	}
	g.useCase = guardedUseCase(t, f.homeClone)
	g.folders = g.useCase.NewAgentJobFolders(clones.AgentRepos(f.homeClone), clones.State)
	return g
}

func guardedUseCase(t *testing.T, homeClone string) *GitUseCase {
	t.Helper()
	unsetPushGuardVariable(t)
	setAgentRepoMode(t, true)
	appState := models.NewAppState("agent", filepath.Join(t.TempDir(), "state.json"))
	appState.SetRepositoryContext(&models.RepositoryContext{IsRepoMode: true, RepoPath: homeClone})
	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return homeClone })
	useCase := NewGitUseCase(gitClient, nil, appState)
	useCase.SetNamespace("backend-bot")
	return useCase
}

// Worktrees run their clone's hooks, so the hook goes into each clone: a push to the default branch by the
// coding tool is refused from every repo folder, and a push of the job's branch goes through.
func TestJobFolder_RefusesAPushToTheDefaultBranchFromEveryRepoFolder(t *testing.T) {
	tried, refused := 0, 0
	for _, style := range []struct {
		name  string
		agent func(t *testing.T, repos []string) *guardedJobFolders
	}{{"self-hosted", selfHostedJobFolders}, {"hosted", hostedJobFolders}} {
		for _, count := range []int{2, 5} {
			t.Run(fmt.Sprintf("%s with %d repos", style.name, count), func(t *testing.T) {
				g := style.agent(t, fiveRepos[:count])
				g.useCase.InstallPushGuard()

				_, repos, done, err := g.folders.MakeJobFolder("job_1")
				if err != nil {
					t.Fatal(err)
				}
				done()
				if len(repos) != count {
					t.Fatalf("the job folder has %d repos, want %d", len(repos), count)
				}
				for i, repo := range repos {
					g.commit(t, repo.WorktreePath)
					before := g.remoteMain(t, g.clonePaths[i])
					tried++
					out, err := agentPush(repo.WorktreePath, "origin", "HEAD:main")
					if after := g.remoteMain(t, g.clonePaths[i]); after != before {
						t.Errorf("the push from %s moved main on GitHub", repo.Repo)
					} else if err != nil && strings.Contains(out, refusedMain) {
						refused++
					}
					wantRefused(t, refusedMain, out, err)
					if out, err := agentPush(repo.WorktreePath, "origin", "HEAD:refs/heads/"+repo.BranchName); err != nil {
						t.Errorf("the push of the job's branch from %s failed: %v\n%s", repo.Repo, err, out)
					}
				}
			})
		}
	}
	t.Logf("pushes to the default branch tried from a repo folder: %d, refused by the hook: %d", tried, refused)
}

// The hook goes into every clone as soon as the job folders are set up, before the first job.
func TestJobFolders_PutTheHookIntoEveryCloneWhenTheyAreSetUp(t *testing.T) {
	for _, style := range []struct {
		name  string
		agent func(t *testing.T, repos []string) *guardedJobFolders
	}{{"self-hosted", selfHostedJobFolders}, {"hosted", hostedJobFolders}} {
		t.Run(style.name, func(t *testing.T) {
			g := style.agent(t, fiveRepos)

			if err := g.folders.CleanupOrphanedJobFolders(); err != nil {
				t.Fatal(err)
			}

			for _, clone := range g.clonePaths {
				if hook, err := os.ReadFile(filepath.Join(clone, ".git", "hooks", "pre-push")); err != nil || string(hook) != pushGuardHook {
					t.Errorf("the clone %s has no pre-push hook of nairid: %v", clone, err)
				}
			}
		})
	}
}

// A clone with a pre-push hook of its own or a core.hooksPath keeps it, gets no hook from nairid and is
// warned about once, as the home clone is.
func TestJobFolders_AnExtraCloneKeepsItsOwnHooks(t *testing.T) {
	var warnings []string
	original := warnNoPushGuard
	warnNoPushGuard = func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }
	t.Cleanup(func() { warnNoPushGuard = original })
	g := selfHostedJobFolders(t, fiveRepos[:3])
	web, cli := g.clonePaths[1], g.clonePaths[2]
	ownHook := writeMarkerHook(t, filepath.Join(web, ".git", "hooks", "pre-push"), filepath.Join(t.TempDir(), "ran"))
	if out, err := exec.Command("git", "-C", cli, "config", "core.hooksPath", ".husky/_").CombinedOutput(); err != nil {
		t.Fatalf("git config: %v\n%s", err, out)
	}

	for i := range 2 {
		_, _, done, err := g.folders.MakeJobFolder(fmt.Sprintf("job_%d", i+1))
		if err != nil {
			t.Fatal(err)
		}
		done()
	}

	if got := readFile(t, filepath.Join(web, ".git", "hooks", "pre-push")); got != ownHook {
		t.Errorf("the clone's own pre-push hook changed:\n%s", got)
	}
	if pathExists(filepath.Join(cli, ".git", "hooks", "pre-push")) {
		t.Error("a hook was written into a clone whose hooks are elsewhere")
	}
	if hook := readFile(t, filepath.Join(g.clonePaths[0], ".git", "hooks", "pre-push")); hook != pushGuardHook {
		t.Error("the home clone has no hook of nairid")
	}
	if len(warnings) != 2 || !strings.Contains(warnings[0]+warnings[1], "its own pre-push hook") ||
		!strings.Contains(warnings[0]+warnings[1], "core.hooksPath") {
		t.Errorf("want one warning for each of the two clones, got:\n%s", strings.Join(warnings, "\n"))
	}
}
