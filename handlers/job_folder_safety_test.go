//go:build !windows

package handlers

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nairid/clients"
	"nairid/models"
)

// The job folder is no repository. With the home folder a git repo, git run by the tool in the job folder finds
// no repository instead of the home folder's, so the agent's commit and push land nowhere, while git in a repo
// folder still finds that repo.
func TestGitRunByTheToolInAJobFolderStopsAtTheJobFolder(t *testing.T) {
	f := newJobFolderFixture(t)
	dotfiles := t.TempDir()
	f.git(dotfiles, "init", "-q", "--bare", "-b", "main")
	f.git(f.home, "init", "-q", "-b", "main")
	f.git(f.home, "commit", "-q", "--allow-empty", "-m", "dotfiles")
	f.git(f.home, "remote", "add", "origin", dotfiles)
	f.git(f.home, "push", "-q", "origin", "main")
	before := f.git(dotfiles, "rev-parse", "main")
	var outputs []string
	f.agent.toolRun = func(ctx context.Context, workDir string) {
		out, _ := clients.BuildAgentCommandWithContextAndWorkDir(ctx, workDir, "sh", "-c",
			`echo "ceiling=${GIT_CEILING_DIRECTORIES-unset}"; echo plan >> PLAN.md
git add -A 2>&1 && git commit -qm "agent commit" 2>&1 && git push -q origin HEAD:main 2>&1
echo "web=$(git -C acme/web rev-parse --show-toplevel)"`).CombinedOutput()
		outputs = append(outputs, string(out))
	}

	f.start(t, "j1", "cmsg_1")
	f.reply(t, "j1", "cmsg_2")

	folder := f.job(t, "j1").WorktreePath
	web, err := filepath.EvalSymlinks(filepath.Join(folder, "acme", "web"))
	if err != nil {
		t.Fatal(err)
	}
	if after := f.git(dotfiles, "rev-parse", "main"); after != before {
		t.Error("the agent's push from the job folder moved main of the home folder's repository")
	}
	if len(outputs) != 2 {
		t.Fatalf("the tool ran %d times, want 2", len(outputs))
	}
	for i, out := range outputs {
		if !strings.Contains(out, "ceiling="+filepath.Dir(folder)+"\n") || !strings.Contains(out, "not a git repository") ||
			!strings.Contains(out, "web="+web+"\n") {
			t.Errorf("turn %d: the tool saw\n%s", i+1, out)
		}
	}
}

func TestTheToolOfAJobWithOneRepoGetsTheTurnsOwnContext(t *testing.T) {
	ctx := context.Background()
	for _, repos := range [][]models.JobRepo{nil, {{Repo: "acme/api", WorktreePath: "/w/acme/api"}}} {
		if toolContext(ctx, repos, "/w") != ctx {
			t.Errorf("a job with the repos %+v gets a context of its own", repos)
		}
	}
}

// The reviewer's case: a push to the default branch from each repo folder of a job folder, with nairid's
// variable set as for the coding tool.
func TestAPushToTheDefaultBranchFromEachRepoFolderOfAJobFolderIsRefused(t *testing.T) {
	f := newJobFolderFixture(t)
	wasRepoMode := clients.IsRepoMode()
	clients.SetRepoMode(true)
	t.Cleanup(func() { clients.SetRepoMode(wasRepoMode) })
	f.handler.gitUseCase.InstallPushGuard()
	f.start(t, "j1", "cmsg_1")

	for i, repo := range f.job(t, "j1").Repos {
		clone := []string{f.api, f.web}[i]
		f.git(repo.WorktreePath, "commit", "-q", "--allow-empty", "-m", "agent commit")
		remote := f.git(clone, "config", "--get", "remote.origin.url")
		before := f.git(remote, "rev-parse", "main")
		cmd := exec.Command("git", "push", "origin", "HEAD:main")
		cmd.Dir = repo.WorktreePath
		cmd.Env = append(os.Environ(), clients.PushGuardVariable+"=1")
		out, err := cmd.CombinedOutput()
		if f.git(remote, "rev-parse", "main") != before || err == nil || !strings.Contains(string(out), "nairid refused this push") {
			t.Errorf("the push to main from %s: err %v, output %q", repo.Repo, err, out)
		}
	}
}
