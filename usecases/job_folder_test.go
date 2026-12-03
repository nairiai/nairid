package usecases

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"nairid/clients"
	"nairid/core/log"
	"nairid/models"
)

// jobFoldersFixture is backend-bot, an agent with the repos acme/api (its home) and acme/web, each a clone of
// its own bare remote, with HOME in a temp folder so every job folder is made and removed there.
type jobFoldersFixture struct {
	git      func(dir string, args ...string) string
	home     string
	api      string
	web      string
	appState *models.AppState
	useCase  *GitUseCase
}

func newJobFoldersFixture(t *testing.T) *jobFoldersFixture {
	t.Helper()
	git := isolatedGit(t)
	t.Setenv("AGENT_EXEC_USER", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	clone := func() string {
		remote, repo := t.TempDir(), t.TempDir()
		git(remote, "init", "-q", "--bare", "-b", "main")
		git(repo, "init", "-q", "-b", "main")
		git(repo, "commit", "-q", "--allow-empty", "-m", "base")
		git(repo, "remote", "add", "origin", remote)
		git(repo, "push", "-q", "-u", "origin", "main")
		return repo
	}
	f := &jobFoldersFixture{git: git, home: home, api: clone(), web: clone()}
	f.appState = models.NewAppState("agent", filepath.Join(t.TempDir(), "state.json"))
	f.appState.SetRepositoryContext(&models.RepositoryContext{IsRepoMode: true, RepoPath: f.api})
	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return f.api })
	f.useCase = NewGitUseCase(gitClient, nil, f.appState)
	f.useCase.SetNamespace("backend-bot")
	return f
}

func (f *jobFoldersFixture) withPool(t *testing.T, size int) *WorktreePool {
	t.Helper()
	base, err := f.useCase.GetWorktreeBasePath()
	if err != nil {
		t.Fatal(err)
	}
	pool := NewWorktreePool(f.useCase.GetGitClient(), base, size)
	f.useCase.SetWorktreePool(pool)
	return pool
}

func (f *jobFoldersFixture) jobFolders(t *testing.T) *JobFolders {
	t.Helper()
	folders, err := f.useCase.NewJobFolders([]AgentRepo{
		{Name: mustParseRepoName(t, "github.com/acme/api"), ClonePath: f.api},
		{Name: mustParseRepoName(t, "github.com/acme/web"), ClonePath: f.web},
	})
	if err != nil {
		t.Fatalf("NewJobFolders: %v", err)
	}
	folders.diskUsedPercent = func(string) (int, error) { return 50, nil }
	return folders
}

func (f *jobFoldersFixture) root() string {
	return filepath.Join(f.home, ".eksec_jobs", "backend-bot")
}

func (f *jobFoldersFixture) makeJobFolder(t *testing.T, folders *JobFolders, jobID string) (string, []models.JobRepo, func()) {
	t.Helper()
	folder, repos, done, err := folders.MakeJobFolder(jobID, "nairid/"+jobID)
	if err != nil {
		t.Fatalf("MakeJobFolder(%s): %v", jobID, err)
	}
	return folder, repos, done
}

func (f *jobFoldersFixture) saveJob(t *testing.T, jobID, folder string, repos []models.JobRepo) {
	t.Helper()
	if err := f.appState.UpdateJobData(jobID, models.JobData{
		JobID: jobID, BranchName: repos[0].BranchName, WorktreePath: folder, Repos: repos,
		ProcessedMessageID: "cmsg_" + jobID, Status: models.JobStatusInProgress,
	}); err != nil {
		t.Fatalf("saving job %s: %v", jobID, err)
	}
}

// pushJobBranches puts every repo's branch on GitHub, so the job folder holds no work that is not on GitHub.
func (f *jobFoldersFixture) pushJobBranches(t *testing.T, repos []models.JobRepo) {
	t.Helper()
	for _, repo := range repos {
		f.git(repo.WorktreePath, "push", "-q", "origin", repo.BranchName)
	}
}

func branchExistsIn(clone, branch string) bool {
	cmd := exec.Command("git", "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	cmd.Dir = clone
	return cmd.Run() == nil
}

func worktreeListedIn(t *testing.T, clone, path string) bool {
	t.Helper()
	cmd := exec.Command("git", "worktree", "list", "--porcelain")
	cmd.Dir = clone
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git worktree list in %s: %v", clone, err)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err == nil {
		path = filepath.Join(resolved, filepath.Base(path))
	}
	return strings.Contains(string(out), "worktree "+path+"\n")
}

func writeFileIn(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestJobFoldersRoot_IsANewFolderOutsideTheWorktreeBase(t *testing.T) {
	for _, execUser := range []string{"", "agentrunner"} {
		f := newJobFoldersFixture(t)
		t.Setenv("AGENT_EXEC_USER", execUser)
		folders := f.jobFolders(t)
		worktreeBase, err := f.useCase.GetWorktreeBasePath()
		if err != nil {
			t.Fatal(err)
		}
		home := f.home
		if execUser != "" {
			home = "/home/agentrunner"
		}
		if want := filepath.Join(home, ".eksec_jobs", "backend-bot"); folders.root != want {
			t.Errorf("AGENT_EXEC_USER=%q: root = %s, want %s", execUser, folders.root, want)
		}
		for _, pair := range [][2]string{{worktreeBase, folders.root}, {folders.root, worktreeBase}} {
			if rel, err := filepath.Rel(pair[0], pair[1]); err != nil || filepath.IsLocal(rel) {
				t.Errorf("AGENT_EXEC_USER=%q: %s is inside %s", execUser, pair[1], pair[0])
			}
		}
	}
}

func TestMakeJobFolder_OneFreshWorktreePerRepoInItsOwnClone(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)

	folder, repos, done := f.makeJobFolder(t, folders, "job_1")
	defer done()

	if want := filepath.Join(f.root(), "job_1"); folder != want {
		t.Errorf("folder = %s, want %s", folder, want)
	}
	want := []models.JobRepo{
		{Repo: "acme/api", ClonePath: f.api, WorktreePath: filepath.Join(folder, "acme", "api"), BranchName: "nairid/job_1"},
		{Repo: "acme/web", ClonePath: f.web, WorktreePath: filepath.Join(folder, "acme", "web"), BranchName: "nairid/job_1"},
	}
	if !reflect.DeepEqual(repos, want) {
		t.Errorf("repos = %+v, want %+v", repos, want)
	}
	for i, repo := range repos {
		other := repos[1-i]
		if !worktreeListedIn(t, repo.ClonePath, repo.WorktreePath) {
			t.Errorf("%s: its clone does not have the worktree %s", repo.Repo, repo.WorktreePath)
		}
		if worktreeListedIn(t, repo.ClonePath, other.WorktreePath) {
			t.Errorf("%s: its clone also has the worktree of %s", repo.Repo, other.Repo)
		}
		if got := f.git(repo.WorktreePath, "branch", "--show-current"); got != "nairid/job_1" {
			t.Errorf("%s: the worktree is on %q, want nairid/job_1", repo.Repo, got)
		}
		if got := f.git(repo.ClonePath, "for-each-ref", "--format=%(upstream)", "refs/heads/nairid/job_1"); got != "" {
			t.Errorf("%s: the job's branch follows %q, want no branch", repo.Repo, got)
		}
	}
	f.saveJob(t, "job_1", folder, repos)
}

func TestMakeJobFolder_NeverResetsOrCleansAClone(t *testing.T) {
	f := newJobFoldersFixture(t)
	heads := map[string]string{}
	for _, clone := range []string{f.api, f.web} {
		writeFileIn(t, filepath.Join(clone, "local.txt"), "a commit that was never pushed")
		f.git(clone, "add", "local.txt")
		f.git(clone, "commit", "-q", "-m", "local")
		writeFileIn(t, filepath.Join(clone, "notes.txt"), "a file git does not know")
		heads[clone] = f.git(clone, "rev-parse", "HEAD")
	}

	folder, _, done := f.makeJobFolder(t, f.jobFolders(t), "job_1")
	defer done()

	for _, clone := range []string{f.api, f.web} {
		if got := f.git(clone, "rev-parse", "HEAD"); got != heads[clone] {
			t.Errorf("%s: HEAD moved from %s to %s", clone, heads[clone], got)
		}
		if !pathExists(filepath.Join(clone, "notes.txt")) {
			t.Errorf("%s: the file git does not know is gone", clone)
		}
	}
	if pathExists(filepath.Join(folder, "acme", "api", "local.txt")) {
		t.Error("the job's worktree holds the clone's unpushed commit, want origin's default branch")
	}
}

func TestMakeJobFolder_TakesNoSpareFolderFromThePool(t *testing.T) {
	f := newJobFoldersFixture(t)
	pool := f.withPool(t, 1)
	pool.diskUsedPercent = func(string) (int, error) { return 50, nil }
	pool.fillToTarget(context.Background())
	if pool.GetPoolSize() != 1 {
		t.Fatalf("the pool has %d spare folders, want 1", pool.GetPoolSize())
	}
	spare := pool.ready[0]

	_, repos, done := f.makeJobFolder(t, f.jobFolders(t), "job_1")
	defer done()

	if pool.GetPoolSize() != 1 || pool.ready[0].Path != spare.Path {
		t.Errorf("the pool's spare folder was taken, want it left for one-repo jobs")
	}
	if !pathExists(spare.Path) || !branchExistsIn(f.api, spare.BranchName) {
		t.Errorf("the spare folder %s or its branch is gone", spare.Path)
	}
	if got := f.git(repos[0].WorktreePath, "branch", "--show-current"); got != "nairid/job_1" {
		t.Errorf("the home repo's worktree is on %q, want a fresh nairid/job_1", got)
	}
}

func TestMakeJobFolder_OnlyForTwoOrMoreRepos(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders, err := f.useCase.NewJobFolders([]AgentRepo{{Name: mustParseRepoName(t, "github.com/acme/api"), ClonePath: f.api}})
	if err != nil {
		t.Fatal(err)
	}

	if _, _, _, err := folders.MakeJobFolder("job_1", "nairid/job_1"); err == nil {
		t.Fatal("MakeJobFolder for an agent with one repo succeeded, want it refused")
	}
	if pathExists(filepath.Join(f.home, ".eksec_jobs")) || branchExistsIn(f.api, "nairid/job_1") {
		t.Error("a refused job folder left a folder or a branch behind")
	}
}

func TestMakeJobFolder_NothingOnAnAlmostFullDisk(t *testing.T) {
	for _, tc := range []struct {
		why      string
		disk     func() (int, error)
		wantMade bool
	}{
		{"94% full", diskAt(94), true},
		{"95% full", diskAt(95), false},
		{"100% full", diskAt(100), false},
		{"a disk that cannot be read", func() (int, error) { return 0, errors.New("statfs failed") }, true},
	} {
		t.Run(tc.why, func(t *testing.T) {
			f := newJobFoldersFixture(t)
			folders := f.jobFolders(t)
			folders.diskUsedPercent = func(path string) (int, error) {
				if path != f.root() {
					t.Errorf("the disk check asked about %s, want the root of the job folders %s", path, f.root())
				}
				return tc.disk()
			}

			_, _, done, err := folders.MakeJobFolder("job_1", "nairid/job_1")

			if made := err == nil; made != tc.wantMade {
				t.Fatalf("MakeJobFolder = %v, want made %v", err, tc.wantMade)
			}
			if !tc.wantMade {
				if !errors.Is(err, ErrDiskAlmostFull) {
					t.Errorf("error = %v, want ErrDiskAlmostFull", err)
				}
				if pathExists(filepath.Join(f.root(), "job_1")) || branchExistsIn(f.api, "nairid/job_1") ||
					branchExistsIn(f.web, "nairid/job_1") {
					t.Error("an almost full disk still got a job folder or a branch")
				}
				return
			}
			done()
		})
	}
}

func TestMakeJobFolder_RemovesWhatWasMadeWhenARepoFails(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	remote := f.git(f.web, "remote", "get-url", "origin")
	f.git(f.web, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone"))

	_, _, _, err := folders.MakeJobFolder("job_1", "nairid/job_1")

	if err == nil {
		t.Fatal("MakeJobFolder with acme/web's origin gone succeeded, want an error")
	}
	folder := filepath.Join(f.root(), "job_1")
	if pathExists(folder) {
		t.Errorf("the half-made folder %s is still there", folder)
	}
	if branchExistsIn(f.api, "nairid/job_1") || worktreeListedIn(t, f.api, filepath.Join(folder, "acme", "api")) {
		t.Error("acme/api still has the half-made job's branch or worktree")
	}

	f.git(f.web, "remote", "set-url", "origin", remote)
	_, _, done := f.makeJobFolder(t, folders, "job_1")
	done()
}

func TestMakeJobFolder_AnOpenJobKeepsItsLayout(t *testing.T) {
	for name, saved := range map[string]models.JobData{
		"several jobs at a time, one repo": {BranchName: "nairid/old", WorktreePath: "/home/agentrunner/.eksec_worktrees/backend-bot/job_1"},
		"one job at a time, one repo":      {BranchName: "nairid/old"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newJobFoldersFixture(t)
			saved.JobID, saved.ProcessedMessageID = "job_1", "cmsg_1"
			if err := f.appState.UpdateJobData("job_1", saved); err != nil {
				t.Fatal(err)
			}

			if _, _, _, err := f.jobFolders(t).MakeJobFolder("job_1", "nairid/job_1"); err == nil {
				t.Fatal("MakeJobFolder for an open job with its own folder succeeded, want it refused")
			}
			if pathExists(filepath.Join(f.root(), "job_1")) || branchExistsIn(f.api, "nairid/job_1") {
				t.Error("the refused job got a job folder or a branch")
			}
		})
	}
}

func TestMakeJobFolder_RefusesAFolderThatIsAlreadyThere(t *testing.T) {
	f := newJobFoldersFixture(t)
	kept := filepath.Join(f.root(), "job_1", "work.txt")
	writeFileIn(t, kept, "work")

	if _, _, _, err := f.jobFolders(t).MakeJobFolder("job_1", "nairid/job_1"); err == nil {
		t.Fatal("MakeJobFolder over an existing folder succeeded, want it refused")
	}
	if !pathExists(kept) {
		t.Error("the file in the existing folder is gone")
	}
}

func TestMakeJobFolder_ChecksTheJobIDBeforeAnyFolder(t *testing.T) {
	f := newJobFoldersFixture(t)

	if _, _, _, err := f.jobFolders(t).MakeJobFolder("../escape", "nairid/escape"); err == nil {
		t.Fatal("MakeJobFolder(../escape) succeeded, want it refused")
	}
	entries, err := os.ReadDir(f.home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 || branchExistsIn(f.api, "nairid/escape") {
		t.Errorf("a refused job id left %v in the home folder, or a branch", entries)
	}
}

func TestMakeJobFolder_TheHomeCloneWaitsForThePoolsLocks(t *testing.T) {
	f := newJobFoldersFixture(t)
	pool := f.withPool(t, 1)
	folders := f.jobFolders(t)
	for _, lock := range []struct {
		name         string
		lock, unlock func()
	}{
		{"the main repo lock", pool.LockMainRepo, pool.UnlockMainRepo},
		{"the branch lock", pool.LockBranches, pool.UnlockBranches},
	} {
		jobID := "job_" + strings.ReplaceAll(lock.name, " ", "_")
		lock.lock()
		finished := make(chan error, 1)
		go func() {
			_, _, done, err := folders.MakeJobFolder(jobID, "nairid/"+jobID)
			if done != nil {
				done()
			}
			finished <- err
		}()

		select {
		case err := <-finished:
			lock.unlock()
			t.Fatalf("with the pool holding %s, the job folder was made anyway (err %v)", lock.name, err)
		case <-time.After(500 * time.Millisecond):
		}
		lock.unlock()
		select {
		case err := <-finished:
			if err != nil {
				t.Fatalf("after the pool let go of %s: %v", lock.name, err)
			}
		case <-time.After(time.Minute):
			t.Fatalf("the job folder was not made after the pool let go of %s", lock.name)
		}
	}
}

func TestNewJobFolders_EachCloneHasItsOwnGitClientAndLock(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)

	api, web := folders.clones[0], folders.clones[1]
	if api.git == web.git || api.repo == web.repo {
		t.Error("two clones share a git client or a lock")
	}
}

func TestNewJobFolders_RefusesAListItCannotLayOut(t *testing.T) {
	f := newJobFoldersFixture(t)
	api := mustParseRepoName(t, "github.com/acme/api")
	web := mustParseRepoName(t, "github.com/acme/web")
	for why, repos := range map[string][]AgentRepo{
		"the home repo is not first":    {{Name: web, ClonePath: f.web}, {Name: api, ClonePath: f.api}},
		"two repos in one clone":        {{Name: api, ClonePath: f.api}, {Name: web, ClonePath: f.api}},
		"a clone that is not absolute":  {{Name: api, ClonePath: f.api}, {Name: web, ClonePath: "acme/web"}},
		"names that are one folder":     {{Name: api, ClonePath: f.api}, {Name: mustParseRepoName(t, "github.com/acme/API"), ClonePath: f.web}},
		"a name that skipped the check": {{Name: api, ClonePath: f.api}, {ClonePath: f.web}},
	} {
		if _, err := f.useCase.NewJobFolders(repos); err == nil {
			t.Errorf("%s: NewJobFolders succeeded, want it refused", why)
		}
	}
	f.useCase.SetNamespace("")
	if _, err := f.useCase.NewJobFolders([]AgentRepo{{Name: api, ClonePath: f.api}, {Name: web, ClonePath: f.web}}); err == nil {
		t.Error("NewJobFolders with no namespace succeeded, want it refused: the root would be shared by every agent")
	}
}

func TestCleanupOrphanedJobFolders_RemovesAFolderNoJobOwnsOnceAllItsWorkIsOnGitHub(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	folder, repos, done := f.makeJobFolder(t, folders, "job_1")
	writeFileIn(t, filepath.Join(folder, "acme", "api", "work.txt"), "work")
	f.git(repos[0].WorktreePath, "add", "work.txt")
	f.git(repos[0].WorktreePath, "commit", "-q", "-m", "work")
	f.pushJobBranches(t, repos)
	done()

	if err := folders.CleanupOrphanedJobFolders(); err != nil {
		t.Fatalf("CleanupOrphanedJobFolders: %v", err)
	}

	if pathExists(folder) {
		t.Errorf("the folder %s that no job owns is still there", folder)
	}
	for _, repo := range repos {
		if worktreeListedIn(t, repo.ClonePath, repo.WorktreePath) {
			t.Errorf("%s still lists the removed worktree", repo.Repo)
		}
		if !branchExistsIn(repo.ClonePath, repo.BranchName) {
			t.Errorf("%s lost the branch %s, want branches kept for their commits", repo.Repo, repo.BranchName)
		}
	}
}

func TestCleanupOrphanedJobFolders_RemovesAFolderThatHoldsOnlyWhatIsSafeToLose(t *testing.T) {
	for _, tc := range []struct {
		why    string
		change func(t *testing.T, f *jobFoldersFixture, folder string, repos []models.JobRepo)
	}{
		{"the files nairid puts there", func(t *testing.T, _ *jobFoldersFixture, folder string, _ []models.JobRepo) {
			for _, name := range JobFolderFiles {
				if !pathExists(filepath.Join(folder, name)) {
					t.Fatalf("the job folder has no %s", name)
				}
			}
		}},
		{"a rules file the agent removed", func(t *testing.T, _ *jobFoldersFixture, folder string, _ []models.JobRepo) {
			if err := os.Remove(filepath.Join(folder, "AGENTS.md")); err != nil {
				t.Fatal(err)
			}
		}},
		{"a repo folder that is gone", func(t *testing.T, _ *jobFoldersFixture, _ string, repos []models.JobRepo) {
			if err := os.RemoveAll(repos[1].WorktreePath); err != nil {
				t.Fatal(err)
			}
		}},
		{"a branch with no commit of its own", func(t *testing.T, f *jobFoldersFixture, _ string, repos []models.JobRepo) {
			f.git(repos[1].WorktreePath, "checkout", "-q", "-b", "nairid/other")
		}},
	} {
		t.Run(tc.why, func(t *testing.T) {
			f := newJobFoldersFixture(t)
			folders := f.jobFolders(t)
			folder, repos, done := f.makeJobFolder(t, folders, "job_1")
			f.pushJobBranches(t, repos)
			done()
			tc.change(t, f, folder, repos)

			if err := folders.CleanupOrphanedJobFolders(); err != nil {
				t.Fatalf("CleanupOrphanedJobFolders: %v", err)
			}

			if pathExists(folder) {
				t.Errorf("the folder %s that no job owns, with nothing in it to lose, is still there", folder)
			}
		})
	}
}

func TestCleanupOrphanedJobFolders_KeepsTheFolderOfASavedJob(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	folder, repos, done := f.makeJobFolder(t, folders, "job_1")
	f.saveJob(t, "job_1", folder, repos)
	done()

	if err := folders.CleanupOrphanedJobFolders(); err != nil {
		t.Fatalf("CleanupOrphanedJobFolders: %v", err)
	}

	for _, repo := range repos {
		if !worktreeListedIn(t, repo.ClonePath, repo.WorktreePath) || !pathExists(repo.WorktreePath) {
			t.Errorf("the saved job lost its %s worktree", repo.Repo)
		}
	}
}

func TestCleanupOrphanedJobFolders_KeepsAFolderBeingMade(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	folder, repos, done := f.makeJobFolder(t, folders, "job_1")
	f.pushJobBranches(t, repos)

	if err := folders.CleanupOrphanedJobFolders(); err != nil {
		t.Fatalf("CleanupOrphanedJobFolders: %v", err)
	}
	if !pathExists(folder) {
		t.Fatal("the clean-up removed the folder of a job that is starting and not saved yet")
	}

	done()
	if err := folders.CleanupOrphanedJobFolders(); err != nil {
		t.Fatalf("CleanupOrphanedJobFolders: %v", err)
	}
	if pathExists(folder) {
		t.Error("the folder of a job that was given up is still there")
	}
}

func TestCleanupOrphanedJobFolders_DeletesNothingWhileHeld(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	folder, _, done := f.makeJobFolder(t, folders, "job_1")
	done()
	statePath := filepath.Join(t.TempDir(), "state.json")
	writeFileIn(t, statePath, "not json")
	if _, err := models.SetAsideUnreadableState(statePath); err != nil {
		t.Fatal(err)
	}
	folders.appState = models.NewAppState("agent", statePath)

	if err := folders.CleanupOrphanedJobFolders(); err != nil {
		t.Fatalf("CleanupOrphanedJobFolders: %v", err)
	}

	if !pathExists(folder) {
		t.Error("the clean-up removed a job folder while a lost state file holds clean-ups back")
	}
}

func TestCleanupOrphanedJobFolders_NeverFollowsALinkOutOfTheRoot(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	folder, repos, done := f.makeJobFolder(t, folders, "job_1")
	done()
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "keep.txt")
	writeFileIn(t, outsideFile, "not the agent's")
	for _, link := range []string{
		filepath.Join(folder, "acme", "api", "escape"),
		filepath.Join(f.root(), "job_2"),
	} {
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(outsideFile, filepath.Join(folder, "acme", "api", "hard.txt")); err != nil {
		t.Fatal(err)
	}
	f.git(repos[0].WorktreePath, "add", "escape", "hard.txt")
	f.git(repos[0].WorktreePath, "commit", "-q", "-m", "a link out and a hard link, both on GitHub")
	f.pushJobBranches(t, repos)

	if err := folders.CleanupOrphanedJobFolders(); err != nil {
		t.Fatalf("CleanupOrphanedJobFolders: %v", err)
	}

	if data, err := os.ReadFile(outsideFile); err != nil || string(data) != "not the agent's" {
		t.Fatal("the clean-up deleted or changed a file outside the root through a planted link")
	}
	if pathExists(folder) {
		t.Error("the folder that no job owns is still there")
	}
}

func TestCleanupOrphanedJobFolders_RefusesARootReachedThroughALink(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	elsewhere := t.TempDir()
	kept := filepath.Join(elsewhere, "backend-bot", "job_9", "keep.txt")
	writeFileIn(t, kept, "not a job folder")
	if err := os.Symlink(elsewhere, filepath.Join(f.home, ".eksec_jobs")); err != nil {
		t.Fatal(err)
	}

	if err := folders.CleanupOrphanedJobFolders(); err == nil {
		t.Error("CleanupOrphanedJobFolders through a linked root succeeded, want it refused")
	}
	if !pathExists(kept) {
		t.Error("the clean-up deleted a folder behind a linked root")
	}
}

func TestCleanupOrphanedJobFolders_RefusesARootThatIsNotItsOwn(t *testing.T) {
	f := newJobFoldersFixture(t)
	worktreeBase, err := f.useCase.GetWorktreeBasePath()
	if err != nil {
		t.Fatal(err)
	}
	for why, change := range map[string]func(folders *JobFolders){
		"the home folder":       func(folders *JobFolders) { folders.root = folders.home },
		"the worktree base":     func(folders *JobFolders) { folders.root = worktreeBase },
		"the filesystem's root": func(folders *JobFolders) { folders.root = "/" },
		"an empty root":         func(folders *JobFolders) { folders.root = "" },
		"no namespace": func(folders *JobFolders) {
			folders.namespace, folders.root = "", filepath.Join(folders.home, ".eksec_jobs")
		},
		"a home at /": func(folders *JobFolders) {
			folders.home, folders.root = "/", filepath.Join("/", ".eksec_jobs", "backend-bot")
		},
	} {
		folders := f.jobFolders(t)
		change(folders)
		for _, dir := range []string{folders.root, f.home, worktreeBase, filepath.Join(f.home, ".eksec_jobs")} {
			if dir != "" && dir != "/" && strings.HasPrefix(dir, f.home) {
				writeFileIn(t, filepath.Join(dir, "job_x", "keep.txt"), "keep")
			}
		}

		if err := folders.CleanupOrphanedJobFolders(); err == nil {
			t.Errorf("%s: CleanupOrphanedJobFolders succeeded, want the root refused", why)
		}
		for _, dir := range []string{f.home, worktreeBase, filepath.Join(f.home, ".eksec_jobs")} {
			if !pathExists(filepath.Join(dir, "job_x", "keep.txt")) {
				t.Errorf("%s: the clean-up deleted %s", why, filepath.Join(dir, "job_x"))
			}
		}
	}
}

func TestCheckRootPath_TakesOnlyTheJobFoldersOwnRoot(t *testing.T) {
	f := newJobFoldersFixture(t)
	if err := f.jobFolders(t).checkRootPath(); err != nil {
		t.Fatalf("checkRootPath of the real root: %v", err)
	}
	for why, change := range map[string]func(folders *JobFolders){
		"the home folder":       func(folders *JobFolders) { folders.root = folders.home },
		"the filesystem's root": func(folders *JobFolders) { folders.root = "/" },
		"an empty root":         func(folders *JobFolders) { folders.root = "" },
		"the parent of the root": func(folders *JobFolders) {
			folders.root = filepath.Join(folders.home, ".eksec_jobs")
		},
		"a root that climbs out": func(folders *JobFolders) {
			folders.root = folders.home + "/.eksec_jobs/backend-bot/../../x"
		},
		"a namespace that climbs out": func(folders *JobFolders) {
			folders.namespace, folders.root = "..", folders.home
		},
		"a relative home": func(folders *JobFolders) {
			folders.home, folders.root = "home", filepath.Join("home", ".eksec_jobs", "backend-bot")
		},
	} {
		folders := f.jobFolders(t)
		change(folders)
		if err := folders.checkRootPath(); err == nil {
			t.Errorf("%s: checkRootPath(%q) = nil, want it refused", why, folders.root)
		}
	}
}

func TestCleanupOrphanedJobFolders_LeavesWhatNoJobCouldHaveMade(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	_, _, done := f.makeJobFolder(t, folders, "job_1")
	done()
	kept := []string{
		filepath.Join(f.root(), "job_2"),
		filepath.Join(f.root(), "notes.d", "keep.txt"),
		filepath.Join(f.root(), "-x", "keep.txt"),
	}
	for _, path := range kept {
		writeFileIn(t, path, "keep")
	}

	if err := folders.CleanupOrphanedJobFolders(); err != nil {
		t.Fatalf("CleanupOrphanedJobFolders: %v", err)
	}

	for _, path := range kept {
		if !pathExists(path) {
			t.Errorf("the clean-up deleted %s, which is not a job folder", path)
		}
	}
}

func TestCleanupOrphanedJobFolders_MakesNothingWhenThereIsNoRoot(t *testing.T) {
	f := newJobFoldersFixture(t)

	if err := f.jobFolders(t).CleanupOrphanedJobFolders(); err != nil {
		t.Fatalf("CleanupOrphanedJobFolders: %v", err)
	}
	if pathExists(filepath.Join(f.home, ".eksec_jobs")) {
		t.Error("the clean-up made the root of the job folders")
	}
}

func TestExistingCleanupsNeverTouchTheJobFolders(t *testing.T) {
	f := newJobFoldersFixture(t)
	f.withPool(t, 1)
	folders := f.jobFolders(t)
	savedFolder, savedRepos, done := f.makeJobFolder(t, folders, "job_1")
	f.saveJob(t, "job_1", savedFolder, savedRepos)
	done()
	orphanFolder, orphanRepos, done := f.makeJobFolder(t, folders, "job_2")
	done()
	var files []string
	for _, repo := range append(savedRepos, orphanRepos...) {
		files = append(files, filepath.Join(repo.WorktreePath, "work.txt"))
		writeFileIn(t, files[len(files)-1], "work")
	}

	for name, cleanup := range map[string]func() error{
		"CleanupStaleJobWorktrees": f.useCase.CleanupStaleJobWorktrees,
		"CleanupOrphanedWorktrees": f.useCase.CleanupOrphanedWorktrees,
		"CleanupStaleBranches":     f.useCase.CleanupStaleBranches,
	} {
		if err := cleanup(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}

	for _, file := range files {
		if !pathExists(file) {
			t.Errorf("an existing clean-up deleted %s", file)
		}
	}
	for _, repo := range append(savedRepos, orphanRepos...) {
		if !worktreeListedIn(t, repo.ClonePath, repo.WorktreePath) {
			t.Errorf("an existing clean-up dropped the worktree %s", repo.WorktreePath)
		}
	}
	if !pathExists(orphanFolder) {
		t.Error("an existing clean-up removed a job folder")
	}
}

func TestJobFolders_JobsThePoolAndTheCleanupNeverWaitOnEachOther(t *testing.T) {
	f := newJobFoldersFixture(t)
	pool := f.withPool(t, 2)
	pool.diskUsedPercent = func(string) (int, error) { return 50, nil }
	pool.staleRefreshInterval = 50 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	pool.Start(ctx)
	defer func() {
		cancel()
		pool.Stop()
	}()
	folders := f.jobFolders(t)

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			jobID := fmt.Sprintf("job_%d", i)
			folder, repos, done, err := folders.MakeJobFolder(jobID, "nairid/"+jobID)
			if err != nil {
				errs <- err
				return
			}
			defer done()
			if err := f.appState.UpdateJobData(jobID, models.JobData{
				JobID: jobID, BranchName: repos[0].BranchName, WorktreePath: folder, Repos: repos, ProcessedMessageID: "cmsg_" + jobID,
			}); err != nil {
				errs <- err
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 5 {
			if err := folders.CleanupOrphanedJobFolders(); err != nil {
				errs <- err
			}
		}
	}()
	finished := make(chan struct{})
	go func() {
		wg.Wait()
		close(finished)
	}()

	select {
	case <-finished:
	case <-time.After(2 * time.Minute):
		t.Fatal("jobs, the pool and the clean-up are still waiting on each other after 2 minutes")
	}
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	for i := range 3 {
		if !pathExists(filepath.Join(f.root(), fmt.Sprintf("job_%d", i), "acme", "web")) {
			t.Errorf("job_%d lost its folder", i)
		}
	}
}

func TestCleanupOrphanedJobFolders_KeepsAFolderWithWorkThatIsNotOnGitHub(t *testing.T) {
	moveAndLink := func(t *testing.T, path string) {
		moved := filepath.Join(t.TempDir(), filepath.Base(path))
		if err := os.Rename(path, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(moved, path); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		why    string
		change func(t *testing.T, f *jobFoldersFixture, folder string, repos []models.JobRepo)
	}{
		{"a file git does not know", func(t *testing.T, _ *jobFoldersFixture, _ string, repos []models.JobRepo) {
			writeFileIn(t, filepath.Join(repos[1].WorktreePath, "notes.txt"), "work")
		}},
		{"a file added but not committed", func(t *testing.T, f *jobFoldersFixture, _ string, repos []models.JobRepo) {
			writeFileIn(t, filepath.Join(repos[1].WorktreePath, "notes.txt"), "work")
			f.git(repos[1].WorktreePath, "add", "notes.txt")
		}},
		{"a commit not pushed", func(t *testing.T, f *jobFoldersFixture, _ string, repos []models.JobRepo) {
			f.git(repos[0].WorktreePath, "commit", "-q", "--allow-empty", "-m", "not pushed")
		}},
		{"a branch never pushed", func(t *testing.T, f *jobFoldersFixture, _ string, repos []models.JobRepo) {
			f.git(repos[1].WorktreePath, "checkout", "-q", "-b", "nairid/other")
			f.git(repos[1].WorktreePath, "commit", "-q", "--allow-empty", "-m", "not pushed")
		}},
		{"a commit not pushed on a branch HEAD left for a pushed one", func(t *testing.T, f *jobFoldersFixture, _ string, repos []models.JobRepo) {
			f.git(repos[1].WorktreePath, "commit", "-q", "--allow-empty", "-m", "not pushed")
			f.git(repos[1].WorktreePath, "checkout", "-q", "-b", "fix/x", "origin/main")
			f.git(repos[1].WorktreePath, "push", "-q", "-u", "origin", "fix/x")
		}},
		{"no branch", func(t *testing.T, f *jobFoldersFixture, _ string, repos []models.JobRepo) {
			f.git(repos[1].WorktreePath, "checkout", "-q", "--detach")
		}},
		{"no reflog", func(t *testing.T, f *jobFoldersFixture, _ string, repos []models.JobRepo) {
			if err := os.Remove(f.git(repos[1].WorktreePath, "rev-parse", "--path-format=absolute", "--git-path", "logs/HEAD")); err != nil {
				t.Fatal(err)
			}
		}},
		{"a change hidden by skip-worktree", func(t *testing.T, f *jobFoldersFixture, _ string, repos []models.JobRepo) {
			hideAChange(t, f, repos[1], "--skip-worktree")
		}},
		{"a change hidden by assume-unchanged", func(t *testing.T, f *jobFoldersFixture, _ string, repos []models.JobRepo) {
			hideAChange(t, f, repos[1], "--assume-unchanged")
		}},
		{"a file above the repo folders", func(t *testing.T, _ *jobFoldersFixture, folder string, _ []models.JobRepo) {
			writeFileIn(t, filepath.Join(folder, "PLAN.md"), "work")
		}},
		{"a file in an owner folder", func(t *testing.T, _ *jobFoldersFixture, folder string, _ []models.JobRepo) {
			writeFileIn(t, filepath.Join(folder, "acme", "notes.md"), "work")
		}},
		{"a folder of no repo", func(t *testing.T, _ *jobFoldersFixture, folder string, _ []models.JobRepo) {
			writeFileIn(t, filepath.Join(folder, "scratch", "script.sh"), "work")
		}},
		{"a repo folder of an owner the agent has no repo of", func(t *testing.T, _ *jobFoldersFixture, folder string, _ []models.JobRepo) {
			writeFileIn(t, filepath.Join(folder, "other", "api", "work.txt"), "work")
		}},
		{"a link above the repo folders", func(t *testing.T, _ *jobFoldersFixture, folder string, _ []models.JobRepo) {
			if err := os.Symlink(t.TempDir(), filepath.Join(folder, "linked")); err != nil {
				t.Fatal(err)
			}
		}},
		{"a link named like a file nairid puts there", func(t *testing.T, _ *jobFoldersFixture, folder string, _ []models.JobRepo) {
			if err := os.Remove(filepath.Join(folder, "AGENTS.md")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), filepath.Join(folder, "AGENTS.md")); err != nil {
				t.Fatal(err)
			}
		}},
		{"a link in place of a repo folder", func(t *testing.T, _ *jobFoldersFixture, _ string, repos []models.JobRepo) {
			moveAndLink(t, repos[1].WorktreePath)
		}},
		{"a link in place of an owner folder", func(t *testing.T, _ *jobFoldersFixture, folder string, _ []models.JobRepo) {
			moveAndLink(t, filepath.Join(folder, "acme"))
		}},
		{"a repo git cannot look at", func(t *testing.T, _ *jobFoldersFixture, _ string, repos []models.JobRepo) {
			writeFileIn(t, filepath.Join(repos[1].WorktreePath, ".git"), "gitdir: "+filepath.Join(t.TempDir(), "gone"))
		}},
		{"a repo above the job folder that git finds instead", func(t *testing.T, f *jobFoldersFixture, _ string, repos []models.JobRepo) {
			homeRemote := t.TempDir()
			f.git(homeRemote, "init", "-q", "--bare", "-b", "main")
			f.git(f.home, "init", "-q", "-b", "main")
			writeFileIn(t, filepath.Join(f.home, ".git", "info", "exclude"), "*\n")
			f.git(f.home, "commit", "-q", "--allow-empty", "-m", "all on GitHub")
			f.git(f.home, "remote", "add", "origin", homeRemote)
			f.git(f.home, "push", "-q", "-u", "origin", "main")
			if err := os.Remove(filepath.Join(repos[1].WorktreePath, ".git")); err != nil {
				t.Fatal(err)
			}
			writeFileIn(t, filepath.Join(repos[1].WorktreePath, "notes.txt"), "work")
		}},
	} {
		t.Run(tc.why, func(t *testing.T) {
			f := newJobFoldersFixture(t)
			folders := f.jobFolders(t)
			folder, repos, done := f.makeJobFolder(t, folders, "job_1")
			f.pushJobBranches(t, repos)
			done()
			tc.change(t, f, folder, repos)
			var before []string
			for _, repo := range repos {
				before = append(before, f.git(repo.ClonePath, "worktree", "list", "--porcelain"))
			}

			if err := folders.CleanupOrphanedJobFolders(); err != nil {
				t.Fatalf("CleanupOrphanedJobFolders: %v", err)
			}

			if !pathExists(folder) {
				t.Fatal("the clean-up removed a job folder with work that is not on GitHub")
			}
			for i, repo := range repos {
				if got := f.git(repo.ClonePath, "worktree", "list", "--porcelain"); got != before[i] {
					t.Errorf("%s: the worktrees changed from\n%s\nto\n%s", repo.Repo, before[i], got)
				}
				if !branchExistsIn(repo.ClonePath, repo.BranchName) {
					t.Errorf("%s lost the branch %s", repo.Repo, repo.BranchName)
				}
			}
		})
	}
}

// hideAChange commits a file in the repo, pushes it, marks it with flag and changes it, so git status does not
// show the change.
func hideAChange(t *testing.T, f *jobFoldersFixture, repo models.JobRepo, flag string) {
	t.Helper()
	writeFileIn(t, filepath.Join(repo.WorktreePath, "tracked.txt"), "pushed")
	f.git(repo.WorktreePath, "add", "tracked.txt")
	f.git(repo.WorktreePath, "commit", "-q", "-m", "tracked")
	f.git(repo.WorktreePath, "push", "-q", "origin", repo.BranchName)
	f.git(repo.WorktreePath, "update-index", flag, "tracked.txt")
	writeFileIn(t, filepath.Join(repo.WorktreePath, "tracked.txt"), "work")
	if status := f.git(repo.WorktreePath, "status", "--porcelain"); status != "" {
		t.Fatalf("git status shows the hidden change: %s", status)
	}
}

func TestCleanupOrphanedJobFolders_AKeptFolderKeepsTheHomeBranchFromTheStaleBranchCleanup(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	folder, repos, done := f.makeJobFolder(t, folders, "job_1")
	f.git(repos[0].WorktreePath, "commit", "-q", "--allow-empty", "-m", "never pushed")
	unpushed := f.git(repos[0].WorktreePath, "rev-parse", "HEAD")
	done()

	if err := folders.CleanupOrphanedJobFolders(); err != nil {
		t.Fatalf("CleanupOrphanedJobFolders: %v", err)
	}
	if err := f.useCase.CleanupStaleBranches(); err != nil {
		t.Fatalf("CleanupStaleBranches: %v", err)
	}

	if !pathExists(folder) {
		t.Error("the clean-up removed a job folder with a commit that is not on GitHub")
	}
	if !branchExistsIn(f.api, repos[0].BranchName) || f.git(f.api, "rev-parse", repos[0].BranchName) != unpushed {
		t.Errorf("the home clone lost the commit that is not on GitHub to the stale-branch clean-up")
	}
}

func TestCleanupOrphanedJobFolders_KeepsCommitsOnABranchHEADLeftThroughTheStaleBranchCleanup(t *testing.T) {
	for i, which := range []string{"the home repo", "another repo"} {
		t.Run(which, func(t *testing.T) {
			f := newJobFoldersFixture(t)
			folders := f.jobFolders(t)
			folder, repos, done := f.makeJobFolder(t, folders, "job_1")
			f.pushJobBranches(t, repos)
			done()
			worktree := repos[i].WorktreePath
			f.git(worktree, "commit", "-q", "--allow-empty", "-m", "not pushed")
			unpushed := f.git(worktree, "rev-parse", "HEAD")
			f.git(worktree, "checkout", "-q", "-b", "fix/x", "origin/main")
			f.git(worktree, "push", "-q", "-u", "origin", "fix/x")

			if err := folders.CleanupOrphanedJobFolders(); err != nil {
				t.Fatalf("CleanupOrphanedJobFolders: %v", err)
			}
			if err := f.useCase.CleanupStaleBranches(); err != nil {
				t.Fatalf("CleanupStaleBranches: %v", err)
			}

			if !pathExists(folder) {
				t.Fatal("the clean-up removed a job folder with a commit that is not on GitHub on a branch HEAD left")
			}
			branches := f.git(repos[i].ClonePath, "for-each-ref", "--contains", unpushed, "--format=%(refname)", "refs/heads/")
			if reflog := f.git(worktree, "log", "-g", "--format=%H", "HEAD", "--"); branches == "" && !strings.Contains(reflog, unpushed) {
				t.Errorf("neither a branch of %s nor the kept worktree's reflog reaches the commit that is not on GitHub", repos[i].Repo)
			}
		})
	}
}

func TestCleanupOrphanedJobFolders_KeepsARepoFolderOfARepoTheAgentNoLongerHas(t *testing.T) {
	f := newJobFoldersFixture(t)
	cli := t.TempDir()
	remote := t.TempDir()
	f.git(remote, "init", "-q", "--bare", "-b", "main")
	f.git(cli, "init", "-q", "-b", "main")
	f.git(cli, "commit", "-q", "--allow-empty", "-m", "base")
	f.git(cli, "remote", "add", "origin", remote)
	f.git(cli, "push", "-q", "-u", "origin", "main")
	agentRepos := []AgentRepo{
		{Name: mustParseRepoName(t, "github.com/acme/api"), ClonePath: f.api},
		{Name: mustParseRepoName(t, "github.com/acme/web"), ClonePath: f.web},
		{Name: mustParseRepoName(t, "github.com/acme/cli"), ClonePath: cli},
	}
	before, err := f.useCase.NewJobFolders(agentRepos)
	if err != nil {
		t.Fatal(err)
	}
	before.diskUsedPercent = func(string) (int, error) { return 50, nil }
	_, repos, done := f.makeJobFolder(t, before, "job_1")
	f.pushJobBranches(t, repos)
	done()
	writeFileIn(t, filepath.Join(repos[2].WorktreePath, "work.txt"), "work")
	after, err := f.useCase.NewJobFolders(agentRepos[:2])
	if err != nil {
		t.Fatal(err)
	}

	if err := after.CleanupOrphanedJobFolders(); err != nil {
		t.Fatalf("CleanupOrphanedJobFolders: %v", err)
	}

	if !pathExists(filepath.Join(repos[2].WorktreePath, "work.txt")) {
		t.Error("the clean-up removed the work in the folder of a repo taken off the agent's list")
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestCleanupOrphanedJobFolders_LogsAKeptFolderOncePerStart(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	_, repos, done := f.makeJobFolder(t, folders, "job_1")
	done()
	writeFileIn(t, filepath.Join(repos[1].WorktreePath, "work.txt"), "work")
	var logged lockedBuffer
	log.SetWriterWithLevel(&logged, slog.LevelDebug)
	defer log.SetWriterWithLevel(os.Stdout, slog.Level(1000))

	for range 3 {
		if err := folders.CleanupOrphanedJobFolders(); err != nil {
			t.Fatalf("CleanupOrphanedJobFolders: %v", err)
		}
	}

	if got := strings.Count(logged.String(), "Keeping the job folder job_1"); got != 1 {
		t.Errorf("the kept folder was logged %d times in 3 runs, want once\n%s", got, logged.String())
	}
}

func TestCleanupOrphanedJobFolders_KeepsAFolderASavedJobOwnsByIDOrByARepo(t *testing.T) {
	for why, saved := range map[string]func(f *jobFoldersFixture, repos []models.JobRepo) models.JobData{
		"a job of that id with no folder saved yet": func(*jobFoldersFixture, []models.JobRepo) models.JobData {
			return models.JobData{JobID: "job_1", ProcessedMessageID: "cmsg_1"}
		},
		"a job that names one of its repo folders": func(f *jobFoldersFixture, repos []models.JobRepo) models.JobData {
			return models.JobData{
				JobID: "job_other", BranchName: "nairid/job_other", WorktreePath: f.root(), ProcessedMessageID: "cmsg_2",
				Repos: []models.JobRepo{repos[1]},
			}
		},
	} {
		t.Run(why, func(t *testing.T) {
			f := newJobFoldersFixture(t)
			folders := f.jobFolders(t)
			folder, repos, done := f.makeJobFolder(t, folders, "job_1")
			f.pushJobBranches(t, repos)
			done()
			job := saved(f, repos)
			if err := f.appState.UpdateJobData(job.JobID, job); err != nil {
				t.Fatal(err)
			}

			if err := folders.CleanupOrphanedJobFolders(); err != nil {
				t.Fatalf("CleanupOrphanedJobFolders: %v", err)
			}

			if !pathExists(folder) {
				t.Error("the clean-up removed a job folder that a saved job owns")
			}
		})
	}
}

func TestNewJobFolders_RefusesACloneWhereNairidDeletesFolders(t *testing.T) {
	f := newJobFoldersFixture(t)
	worktreeBase, err := f.useCase.GetWorktreeBasePath()
	if err != nil {
		t.Fatal(err)
	}
	remote := f.git(f.web, "remote", "get-url", "origin")
	clone := func(parent string) string {
		if err := os.MkdirAll(parent, 0o755); err != nil {
			t.Fatal(err)
		}
		f.git(parent, "clone", "-q", remote, "web")
		return filepath.Join(parent, "web")
	}
	linked := filepath.Join(t.TempDir(), "web")
	if err := os.Symlink(clone(filepath.Join(f.root(), "linked")), linked); err != nil {
		t.Fatal(err)
	}
	for why, clonePath := range map[string]string{
		"in the root of its job folders":       clone(filepath.Join(f.root(), "clones", "acme")),
		"in the job folders of another agent":  clone(filepath.Join(f.home, ".eksec_jobs", "other-agent")),
		"in the worktree base":                 clone(worktreeBase),
		"reached through a link into the root": linked,
	} {
		_, err := f.useCase.NewJobFolders([]AgentRepo{
			{Name: mustParseRepoName(t, "github.com/acme/api"), ClonePath: f.api},
			{Name: mustParseRepoName(t, "github.com/acme/web"), ClonePath: clonePath},
		})
		if err == nil {
			t.Errorf("%s: NewJobFolders took the clone %s, want it refused: the clean-up there would delete it", why, clonePath)
		}
	}
}

func TestNewJobFolders_TakesAClonePathWithASlashAtTheEnd(t *testing.T) {
	f := newJobFoldersFixture(t)

	folders, err := f.useCase.NewJobFolders([]AgentRepo{
		{Name: mustParseRepoName(t, "github.com/acme/api"), ClonePath: f.api + string(filepath.Separator)},
		{Name: mustParseRepoName(t, "github.com/acme/web"), ClonePath: f.web + string(filepath.Separator)},
	})

	if err != nil {
		t.Fatalf("NewJobFolders with a slash at the end of the clone paths: %v", err)
	}
	if folders.clones[0].path != f.api || folders.clones[1].path != f.web {
		t.Errorf("clone paths = %s, %s; want %s, %s", folders.clones[0].path, folders.clones[1].path, f.api, f.web)
	}
}
