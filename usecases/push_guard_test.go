package usecases

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"nairid/clients"
	"nairid/models"
)

const refusedMain = "nairid refused this push: main is the default branch of this repository."

type guardedRepo struct {
	git     func(dir string, args ...string) string
	remote  string
	repo    string
	client  *clients.GitClient
	useCase *GitUseCase
}

// newGuardedRepo clones a bare remote whose default branch is defaultBranch, as a customer or the
// hosted image does, for a self-hosted agent with a repo.
func newGuardedRepo(t *testing.T, defaultBranch string, cloneArgs ...string) *guardedRepo {
	t.Helper()
	git := isolatedGit(t)
	t.Setenv("AGENT_EXEC_USER", "")
	unsetPushGuardVariable(t)
	setAgentRepoMode(t, true)
	r := &guardedRepo{git: git, remote: t.TempDir(), repo: filepath.Join(t.TempDir(), "repo")}
	seed := t.TempDir()
	git(r.remote, "init", "-q", "--bare", "-b", defaultBranch)
	git(seed, "init", "-q", "-b", defaultBranch)
	git(seed, "commit", "-q", "--allow-empty", "-m", "base")
	git(seed, "push", "-q", r.remote, defaultBranch)
	git("", append(append([]string{"clone", "-q"}, cloneArgs...), r.remote, r.repo)...)

	r.client = clients.NewGitClient()
	r.client.SetRepoPathProvider(func() string { return r.repo })
	appState := models.NewAppState("agent", filepath.Join(t.TempDir(), "state.json"))
	appState.SetRepositoryContext(&models.RepositoryContext{IsRepoMode: true, RepoPath: r.repo})
	r.useCase = NewGitUseCase(r.client, appState)
	return r
}

// unsetPushGuardVariable keeps a variable in the test runner's own environment out of these tests.
func unsetPushGuardVariable(t *testing.T) {
	t.Helper()
	t.Setenv(clients.PushGuardVariable, "")
	if err := os.Unsetenv(clients.PushGuardVariable); err != nil {
		t.Fatal(err)
	}
}

func setAgentRepoMode(t *testing.T, isRepoMode bool) {
	t.Helper()
	original := clients.IsRepoMode()
	clients.SetRepoMode(isRepoMode)
	t.Cleanup(func() { clients.SetRepoMode(original) })
}

func (r *guardedRepo) hookPath() string {
	return filepath.Join(r.repo, ".git", "hooks", "pre-push")
}

func (r *guardedRepo) writeHook(t *testing.T, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(r.hookPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.hookPath(), []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (r *guardedRepo) commitFile(t *testing.T, name, content string) {
	t.Helper()
	path := filepath.Join(r.repo, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	r.git(r.repo, "add", name)
	r.git(r.repo, "commit", "-q", "-m", "add "+name)
}

func (r *guardedRepo) remoteBranch(branch string) string {
	out, _ := exec.Command("git", "-C", r.remote, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Output()
	return strings.TrimSpace(string(out))
}

func (r *guardedRepo) startJobBranch(t *testing.T, dir string) {
	t.Helper()
	r.git(dir, "checkout", "-q", "-b", "nairid/job")
	r.git(dir, "commit", "-q", "--allow-empty", "-m", "agent work")
}

// agentPush runs git push with the environment nairid gives its coding tool.
func agentPush(dir string, args ...string) (string, error) {
	cmd := clients.BuildAgentCommandWithContext(context.Background(), "git", append([]string{"push"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// personPush runs git push the way a person in a shell does, without nairid's variable.
func personPush(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"push"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func wantRefused(t *testing.T, refusal, out string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(out, refusal) {
		t.Errorf("want the push refused with %q, got err %v:\n%s", refusal, err, out)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

// writeMarkerHook writes a hook of the customer's own that appends its name to ranLog when git runs it.
func writeMarkerHook(t *testing.T, path, ranLog string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	content := "#!/bin/sh\necho \"$(basename \"$0\")\" >> '" + ranLog + "'\nexit 0\n"
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return content
}

func TestPushGuard_RefusesTheAgentsPushToTheDefaultBranch(t *testing.T) {
	r := newGuardedRepo(t, "main")
	r.useCase.InstallPushGuard()
	r.startJobBranch(t, r.repo)
	mainBefore := r.remoteBranch("main")

	for _, args := range [][]string{
		{"origin", "HEAD:main"},
		{"origin", "HEAD:refs/heads/main"},
		{"--force", "origin", "HEAD:main"},
	} {
		out, err := agentPush(r.repo, args...)
		wantRefused(t, refusedMain, out, err)
		if want := refusedMain + "\nPush your work to a branch of its own and open a pull request.\n"; !strings.Contains(out, want) {
			t.Errorf("want the refusal %q, got:\n%s", want, out)
		}
		if strings.Contains(out, ".git/hooks") {
			t.Errorf("the refusal points at the hook's file:\n%s", out)
		}
	}

	r.git(r.repo, "checkout", "-q", "main")
	r.git(r.repo, "commit", "-q", "--allow-empty", "-m", "straight on main")
	out, err := agentPush(r.repo)
	wantRefused(t, refusedMain, out, err)

	if after := r.remoteBranch("main"); after != mainBefore {
		t.Errorf("origin/main moved from %s to %s", mainBefore, after)
	}
}

func TestPushGuard_RefusesADeleteOfTheDefaultBranch(t *testing.T) {
	r := newGuardedRepo(t, "main")
	r.git(r.remote, "config", "receive.denyDeleteCurrent", "ignore")
	r.useCase.InstallPushGuard()
	mainBefore := r.remoteBranch("main")

	for _, args := range [][]string{{"origin", ":main"}, {"origin", "--delete", "main"}} {
		out, err := agentPush(r.repo, args...)
		wantRefused(t, refusedMain, out, err)
	}
	if after := r.remoteBranch("main"); after != mainBefore {
		t.Errorf("origin/main is %q after the deletes, want %s", after, mainBefore)
	}
}

func TestPushGuard_LetsTheAgentPushItsOwnBranch(t *testing.T) {
	r := newGuardedRepo(t, "main")
	r.useCase.InstallPushGuard()
	r.startJobBranch(t, r.repo)

	if out, err := agentPush(r.repo, "-u", "origin", "HEAD"); err != nil {
		t.Fatalf("push of the job's branch: %v\n%s", err, out)
	}
	if out, err := agentPush(r.repo, "origin", "HEAD:refs/tags/v1"); err != nil {
		t.Fatalf("push of a tag: %v\n%s", err, out)
	}
	if remote, local := r.remoteBranch("nairid/job"), r.git(r.repo, "rev-parse", "HEAD"); remote != local {
		t.Errorf("origin/nairid/job = %q, want %s", remote, local)
	}
}

func TestPushGuard_WorksFromAJobFolder(t *testing.T) {
	r := newGuardedRepo(t, "main")
	r.useCase.InstallPushGuard()
	jobFolder := filepath.Join(t.TempDir(), "job")
	if err := r.client.CreateWorktree(jobFolder, "nairid/job", "origin/main"); err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	r.git(jobFolder, "commit", "-q", "--allow-empty", "-m", "agent work")

	out, err := agentPush(jobFolder, "origin", "HEAD:main")
	wantRefused(t, refusedMain, out, err)
	if out, err := agentPush(jobFolder, "-u", "origin", "HEAD"); err != nil {
		t.Fatalf("push of the job's branch from its folder: %v\n%s", err, out)
	}
	if r.remoteBranch("nairid/job") == "" {
		t.Error("the job's branch is not on the remote")
	}
}

func TestPushGuard_DoesNotStopAPersonsPush(t *testing.T) {
	r := newGuardedRepo(t, "main")
	r.useCase.InstallPushGuard()
	r.git(r.repo, "commit", "-q", "--allow-empty", "-m", "a person's own commit")

	if out, err := personPush(r.repo, "origin", "main"); err != nil {
		t.Fatalf("a person's push to main: %v\n%s", err, out)
	}
	if remote, local := r.remoteBranch("main"), r.git(r.repo, "rev-parse", "HEAD"); remote != local {
		t.Errorf("origin/main = %s, want the person's commit %s", remote, local)
	}
}

// nairid's own git never gets the variable, so the hook never stops it. Keeping nairid's own pushes
// off the default branch is nairid's job, not the hook's.
func TestPushGuard_DoesNotApplyToNairidsOwnPush(t *testing.T) {
	r := newGuardedRepo(t, "main")
	r.useCase.InstallPushGuard()
	jobFolder := filepath.Join(t.TempDir(), "job")
	if err := r.client.CreateWorktree(jobFolder, "nairid/job", "origin/main"); err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	writeHalfDoneFile(t, jobFolder)

	if _, err := r.useCase.CommitStoppedWork(jobFolder, "nairid/job"); err != nil {
		t.Fatalf("CommitStoppedWork: %v", err)
	}
	if r.remoteBranch("nairid/job") == "" {
		t.Error("nairid's save of the job's branch did not reach the remote")
	}

	mainBefore := r.remoteBranch("main")
	r.git(r.repo, "commit", "-q", "--allow-empty", "-m", "on main")
	if err := r.client.PushBranchFromWorktree(r.repo, "main", "nairid/job", nil); !errors.Is(err, clients.ErrNotPushable) {
		t.Fatalf("nairid's own push of the default branch: got %v, want nairid's own refusal", err)
	}
	if r.remoteBranch("main") != mainBefore {
		t.Error("the default branch moved on the remote")
	}
}

// The hook stops a slip, not an agent set on it: --no-verify skips every pre-push hook.
func TestPushGuard_NoVerifySkipsIt(t *testing.T) {
	r := newGuardedRepo(t, "main")
	r.useCase.InstallPushGuard()
	r.startJobBranch(t, r.repo)

	if out, err := agentPush(r.repo, "--no-verify", "origin", "HEAD:main"); err != nil {
		t.Fatalf("want --no-verify to skip the hook, got %v\n%s", err, out)
	}
	if remote, local := r.remoteBranch("main"), r.git(r.repo, "rev-parse", "HEAD"); remote != local {
		t.Errorf("origin/main = %s, want %s", remote, local)
	}
}

func TestPushGuard_ReadsTheDefaultBranchWhenItRuns(t *testing.T) {
	r := newGuardedRepo(t, "trunk")
	r.useCase.InstallPushGuard()
	if hook := readFile(t, r.hookPath()); strings.Contains(hook, "trunk") {
		t.Fatalf("the default branch's name is written into the hook:\n%s", hook)
	}
	r.startJobBranch(t, r.repo)

	if out, err := agentPush(r.repo, "origin", "HEAD:main"); err != nil {
		t.Errorf("main is not the default branch here, its push was refused: %v\n%s", err, out)
	}
	out, err := agentPush(r.repo, "origin", "HEAD:trunk")
	wantRefused(t, "nairid refused this push: trunk is the default branch", out, err)

	r.git(r.remote, "symbolic-ref", "HEAD", "refs/heads/main")
	r.git(r.repo, "remote", "set-head", "origin", "--auto")
	if out, err := agentPush(r.repo, "origin", "HEAD:trunk"); err != nil {
		t.Errorf("trunk is no longer the default branch, its push was refused: %v\n%s", err, out)
	}
	r.git(r.repo, "commit", "-q", "--allow-empty", "-m", "more agent work")
	out, err = agentPush(r.repo, "origin", "HEAD:main")
	wantRefused(t, refusedMain, out, err)
}

func TestPushGuard_AsksTheRemoteWhenTheCloneDoesNotKnowTheDefaultBranch(t *testing.T) {
	r := newGuardedRepo(t, "main")
	r.useCase.InstallPushGuard()
	r.git(r.repo, "remote", "set-head", "origin", "--delete")
	r.startJobBranch(t, r.repo)

	out, err := agentPush(r.repo, "origin", "HEAD:main")
	wantRefused(t, refusedMain, out, err)
	if out, err := agentPush(r.repo, "-u", "origin", "HEAD"); err != nil {
		t.Fatalf("push of the job's branch: %v\n%s", err, out)
	}
}

func TestPushGuard_LeavesTheRepositorysOwnPrePushAlone(t *testing.T) {
	r := newGuardedRepo(t, "main")
	ranLog := filepath.Join(t.TempDir(), "ran")
	own := writeMarkerHook(t, r.hookPath(), ranLog)

	r.useCase.InstallPushGuard()

	if got := readFile(t, r.hookPath()); got != own {
		t.Fatalf("the repository's own pre-push changed:\n%s", got)
	}
	r.startJobBranch(t, r.repo)
	if out, err := agentPush(r.repo, "-u", "origin", "HEAD"); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	if ran := readFile(t, ranLog); ran != "pre-push\n" {
		t.Errorf("the repository's own pre-push ran %q times, want once", ran)
	}
}

func TestPushGuard_LeavesTheRepositorysOtherHooksAlone(t *testing.T) {
	r := newGuardedRepo(t, "main")
	ranLog := filepath.Join(t.TempDir(), "ran")
	preCommit := filepath.Join(r.repo, ".git", "hooks", "pre-commit")
	own := writeMarkerHook(t, preCommit, ranLog)

	r.useCase.InstallPushGuard()

	if got := readFile(t, preCommit); got != own {
		t.Fatalf("the repository's own pre-commit changed:\n%s", got)
	}
	r.startJobBranch(t, r.repo)
	if ran := readFile(t, ranLog); ran != "pre-commit\n" {
		t.Errorf("the repository's own pre-commit log is %q, want one run", ran)
	}
	out, err := agentPush(r.repo, "origin", "HEAD:main")
	wantRefused(t, refusedMain, out, err)
}

// A core.hooksPath at any level gets no hook from nairid, in no folder, also when it names .git/hooks.
// The customer's hooks there run as before, so a push to main goes through: the known limit.
func TestPushGuard_NoHookWhenCoreHooksPathIsSet(t *testing.T) {
	writeConfig := func(t *testing.T, hooksDir string) string {
		path := filepath.Join(t.TempDir(), "gitconfig")
		if err := os.WriteFile(path, []byte("[core]\n\thooksPath = "+hooksDir+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	hookNames := func(t *testing.T, dir string) []string {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		return names
	}
	for _, level := range []string{"repo", "repo, set to .git/hooks", "user", "machine"} {
		t.Run(level, func(t *testing.T) {
			r := newGuardedRepo(t, "main")
			ownHooks := filepath.Join(r.repo, ".husky", "_")
			if level == "repo, set to .git/hooks" {
				ownHooks = filepath.Dir(r.hookPath())
			}
			ranLog := filepath.Join(t.TempDir(), "ran")
			own := writeMarkerHook(t, filepath.Join(ownHooks, "pre-commit"), ranLog)
			namesBefore := hookNames(t, ownHooks)
			switch level {
			case "repo":
				r.git(r.repo, "config", "core.hooksPath", ".husky/_")
			case "repo, set to .git/hooks":
				r.git(r.repo, "config", "core.hooksPath", ".git/hooks")
			case "user":
				t.Setenv("GIT_CONFIG_GLOBAL", writeConfig(t, ownHooks))
			case "machine":
				t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
				t.Setenv("GIT_CONFIG_SYSTEM", writeConfig(t, ownHooks))
			}

			r.useCase.InstallPushGuard()

			for _, path := range []string{r.hookPath(), filepath.Join(ownHooks, "pre-push")} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Errorf("nairid wrote %s although core.hooksPath is set (%v)", path, err)
				}
			}
			if names := hookNames(t, ownHooks); !slices.Equal(names, namesBefore) {
				t.Errorf("the customer's hooks folder went from %v to %v", namesBefore, names)
			}
			if got := readFile(t, filepath.Join(ownHooks, "pre-commit")); got != own {
				t.Errorf("the customer's pre-commit changed:\n%s", got)
			}
			r.startJobBranch(t, r.repo)
			if ran := readFile(t, ranLog); ran != "pre-commit\n" {
				t.Errorf("the customer's own pre-commit log is %q, want one run", ran)
			}
			if out, err := agentPush(r.repo, "origin", "HEAD:main"); err != nil {
				t.Errorf("with no nairid hook the push goes through, got %v\n%s", err, out)
			}
		})
	}
}

func TestPushGuard_NothingOutsideTheRepositorysOwnGitFolder(t *testing.T) {
	t.Run("separate git folder", func(t *testing.T) {
		gitDir := filepath.Join(t.TempDir(), "elsewhere.git")
		r := newGuardedRepo(t, "main", "--separate-git-dir="+gitDir)

		r.useCase.InstallPushGuard()

		if _, err := os.Lstat(filepath.Join(gitDir, "hooks", "pre-push")); !os.IsNotExist(err) {
			t.Errorf("nairid wrote a hook into a git folder outside the repo (%v)", err)
		}
	})
	t.Run("the repo is a worktree of another clone", func(t *testing.T) {
		r := newGuardedRepo(t, "main")
		linked := filepath.Join(t.TempDir(), "linked")
		r.git(r.repo, "worktree", "add", "-q", linked, "-b", "linked")
		r.client.SetRepoPathProvider(func() string { return linked })
		appState := models.NewAppState("agent", filepath.Join(t.TempDir(), "state.json"))
		appState.SetRepositoryContext(&models.RepositoryContext{IsRepoMode: true, RepoPath: linked})

		NewGitUseCase(r.client, appState).InstallPushGuard()

		if _, err := os.Lstat(r.hookPath()); !os.IsNotExist(err) {
			t.Errorf("nairid wrote a hook into the other clone's git folder (%v)", err)
		}
	})
	t.Run("git reads the hooks of another clone", func(t *testing.T) {
		r := newGuardedRepo(t, "main")
		other := filepath.Join(t.TempDir(), "other")
		r.git("", "clone", "-q", r.remote, other)
		t.Setenv("GIT_DIR", filepath.Join(other, ".git"))

		r.useCase.InstallPushGuard()

		for _, path := range []string{r.hookPath(), filepath.Join(other, ".git", "hooks", "pre-push")} {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Errorf("nairid wrote %s although git reads the hooks of another clone (%v)", path, err)
			}
		}
	})
}

func TestPushGuard_NothingThroughALinkedHooksFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra rights on Windows")
	}
	for _, target := range []string{"a folder the repository tracks", "a folder outside the clone"} {
		t.Run(target, func(t *testing.T) {
			r := newGuardedRepo(t, "main")
			hooks := filepath.Join(t.TempDir(), "shared-hooks")
			link := hooks
			if target == "a folder the repository tracks" {
				hooks = filepath.Join(r.repo, ".githooks")
				link = filepath.Join("..", ".githooks")
			}
			if err := os.MkdirAll(hooks, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(hooks, "README"), []byte("the team's hooks\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if target == "a folder the repository tracks" {
				r.git(r.repo, "add", ".githooks")
				r.git(r.repo, "commit", "-q", "-m", "the team's hooks")
			}
			hooksDir := filepath.Dir(r.hookPath())
			if err := os.RemoveAll(hooksDir); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(link, hooksDir); err != nil {
				t.Fatal(err)
			}

			r.useCase.InstallPushGuard()

			entries, err := os.ReadDir(hooks)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 || entries[0].Name() != "README" {
				t.Errorf("nairid wrote into the linked hooks folder: %v", entries)
			}
			if info, err := os.Lstat(hooksDir); err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Errorf("the linked hooks folder was replaced (%v)", err)
			}
			if status := r.git(r.repo, "status", "--porcelain"); status != "" {
				t.Errorf("the clone has changes nobody made:\n%s", status)
			}
			r.startJobBranch(t, r.repo)
			if out, err := agentPush(r.repo, "-u", "origin", "HEAD"); err != nil {
				t.Fatalf("push of the job's branch: %v\n%s", err, out)
			}
		})
	}
}

// The hook hands the remote's name to git after "--", so a name that reads as an option runs nothing.
func TestPushGuard_ARemoteNameThatStartsWithADashRunsNothing(t *testing.T) {
	r := newGuardedRepo(t, "main")
	r.useCase.InstallPushGuard()
	remoteName := "--upload-pack=touch ran;:"
	r.git(r.repo, "config", "remote."+remoteName+".url", r.remote)
	r.startJobBranch(t, r.repo)
	mainBefore := r.remoteBranch("main")

	out, err := agentPush(r.repo, "--", remoteName, "HEAD:main")
	wantRefused(t, refusedMain, out, err)
	if _, err := os.Lstat(filepath.Join(r.repo, "ran")); !os.IsNotExist(err) {
		t.Errorf("the remote's name ran as a command (%v)", err)
	}
	if after := r.remoteBranch("main"); after != mainBefore {
		t.Errorf("origin/main moved from %s to %s", mainBefore, after)
	}
}

// Git LFS needs a pre-push hook of its own to upload file contents, and its installer stops when
// another pre-push is there. So a repository that uses LFS gets no hook from nairid.
func TestPushGuard_NoHookForARepositoryThatUsesGitLFS(t *testing.T) {
	lfsAttributes := "*.psd filter=lfs diff=lfs merge=lfs -text\n"
	for _, setup := range []string{".gitattributes", "a .gitattributes in a subfolder", "git-lfs data in .git/lfs"} {
		t.Run(setup, func(t *testing.T) {
			r := newGuardedRepo(t, "main")
			switch setup {
			case ".gitattributes":
				r.commitFile(t, ".gitattributes", lfsAttributes)
			case "a .gitattributes in a subfolder":
				r.commitFile(t, filepath.Join("design", ".gitattributes"), lfsAttributes)
			case "git-lfs data in .git/lfs":
				if err := os.MkdirAll(filepath.Join(r.repo, ".git", "lfs", "objects"), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			r.useCase.InstallPushGuard()

			if _, err := os.Lstat(r.hookPath()); !os.IsNotExist(err) {
				t.Errorf("a repository that uses Git LFS got nairid's hook (%v)", err)
			}
		})
	}
}

func TestPushGuard_RemovesItsOwnHookWhenGitLFSShowsUpLater(t *testing.T) {
	r := newGuardedRepo(t, "main")
	r.useCase.InstallPushGuard()
	if got := readFile(t, r.hookPath()); got != pushGuardHook {
		t.Fatalf("no hook before LFS:\n%s", got)
	}

	r.commitFile(t, ".gitattributes", "*.psd filter=lfs diff=lfs merge=lfs -text\n")
	r.useCase.InstallPushGuard()

	if _, err := os.Lstat(r.hookPath()); !os.IsNotExist(err) {
		t.Errorf("nairid's hook is still there after the repository started to use Git LFS (%v)", err)
	}
	r.useCase.InstallPushGuard()
	if _, err := os.Lstat(r.hookPath()); !os.IsNotExist(err) {
		t.Errorf("nairid wrote its hook back into a repository that uses Git LFS (%v)", err)
	}
}

func TestPushGuard_LeavesGitLFSsOwnHookAlone(t *testing.T) {
	r := newGuardedRepo(t, "main")
	lfsHook := "#!/bin/sh\ncommand -v git-lfs >/dev/null 2>&1 || exit 2\ngit lfs pre-push \"$@\"\n"
	r.writeHook(t, lfsHook)
	r.commitFile(t, ".gitattributes", "*.psd filter=lfs diff=lfs merge=lfs -text\n")

	r.useCase.InstallPushGuard()

	if got := readFile(t, r.hookPath()); got != lfsHook {
		t.Errorf("Git LFS's own pre-push changed:\n%s", got)
	}
}

func TestPushGuard_WarnsOncePerRepositoryAndReason(t *testing.T) {
	var warnings []string
	original := warnNoPushGuard
	warnNoPushGuard = func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }
	t.Cleanup(func() { warnNoPushGuard = original })
	r := newGuardedRepo(t, "main")
	writeMarkerHook(t, r.hookPath(), filepath.Join(t.TempDir(), "ran"))

	r.useCase.InstallPushGuard()
	r.useCase.InstallPushGuard()
	r.git(r.repo, "config", "core.hooksPath", ".husky/_")
	r.useCase.InstallPushGuard()
	r.useCase.InstallPushGuard()

	if len(warnings) != 2 {
		t.Errorf("want one warning for each of the two reasons, got %d:\n%s", len(warnings), strings.Join(warnings, "\n"))
	}
}

func TestPushGuard_DoesNotWriteThroughAPlantedLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra rights on Windows")
	}
	r := newGuardedRepo(t, "main")
	target := filepath.Join(t.TempDir(), "nairid-owned-file")
	planted := "#!/bin/sh\n" + pushGuardMarker + "\nexit 0\n"
	if err := os.WriteFile(target, []byte(planted), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(r.hookPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, r.hookPath()); err != nil {
		t.Fatal(err)
	}

	r.useCase.InstallPushGuard()

	if got := readFile(t, target); got != planted {
		t.Errorf("nairid wrote through the link:\n%s", got)
	}
	if info, err := os.Lstat(r.hookPath()); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the planted link was replaced (%v)", err)
	}
}

func TestPushGuard_ReplacesOnlyItsOwnFileAndOnlyWhenItChanged(t *testing.T) {
	r := newGuardedRepo(t, "main")
	r.writeHook(t, "#!/bin/sh\n"+pushGuardMarker+"\nexit 0\n")

	r.useCase.InstallPushGuard()
	if got := readFile(t, r.hookPath()); got != pushGuardHook {
		t.Fatalf("an older nairid hook was not replaced:\n%s", got)
	}
	before, err := os.Stat(r.hookPath())
	if err != nil {
		t.Fatal(err)
	}

	r.useCase.InstallPushGuard()
	after, err := os.Stat(r.hookPath())
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Error("an unchanged hook was written again")
	}
	if runtime.GOOS != "windows" && after.Mode().Perm()&0o111 == 0 {
		t.Errorf("the hook is not executable: %v", after.Mode())
	}
}

// The hosted image's git has no hook templates, so its clones have no .git/hooks folder.
func TestPushGuard_MakesTheHooksFolderWhenTheCloneHasNone(t *testing.T) {
	r := newGuardedRepo(t, "main", "--template="+t.TempDir())
	if _, err := os.Stat(filepath.Dir(r.hookPath())); !os.IsNotExist(err) {
		t.Fatalf("the clone has a hooks folder (%v)", err)
	}

	r.useCase.InstallPushGuard()

	r.startJobBranch(t, r.repo)
	out, err := agentPush(r.repo, "origin", "HEAD:main")
	wantRefused(t, refusedMain, out, err)
}

func TestPushGuard_NothingForAnAgentWithNoRepo(t *testing.T) {
	r := newGuardedRepo(t, "main")
	setAgentRepoMode(t, false)

	r.useCase.InstallPushGuard()

	if _, err := os.Lstat(r.hookPath()); !os.IsNotExist(err) {
		t.Errorf("an agent with no repo got a hook (%v)", err)
	}

	appState := models.NewAppState("agent", filepath.Join(t.TempDir(), "state.json"))
	appState.SetRepositoryContext(&models.RepositoryContext{IsRepoMode: false})
	NewGitUseCase(nil, appState).InstallPushGuard()
}

func TestPrepareForNewConversation_WritesTheHookBackWhenItIsGone(t *testing.T) {
	r := newGuardedRepo(t, "main")

	if _, err := r.useCase.PrepareForNewConversation("hint"); err != nil {
		t.Fatalf("PrepareForNewConversation: %v", err)
	}

	r.git(r.repo, "commit", "-q", "--allow-empty", "-m", "agent work")
	out, err := agentPush(r.repo, "origin", "HEAD:main")
	wantRefused(t, refusedMain, out, err)
}

func TestPrepareForNewConversationWithWorktree_WritesTheHookBackWhenItIsGone(t *testing.T) {
	r := newGuardedRepo(t, "main")
	t.Setenv("HOME", t.TempDir())

	_, jobFolder, err := r.useCase.PrepareForNewConversationWithWorktree("job_a", "hint")
	if err != nil {
		t.Fatalf("PrepareForNewConversationWithWorktree: %v", err)
	}

	r.git(jobFolder, "commit", "-q", "--allow-empty", "-m", "agent work")
	out, err := agentPush(jobFolder, "origin", "HEAD:main")
	wantRefused(t, refusedMain, out, err)
}
