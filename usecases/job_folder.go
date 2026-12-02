package usecases

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"nairid/clients"
	"nairid/core/log"
	"nairid/models"
	"nairid/utils"
)

// ErrDiskAlmostFull means a job's folders were not made because the disk is almost full. Nothing was made.
var ErrDiskAlmostFull = errors.New("the disk is almost full, so the job's folders were not made")

// jobFoldersDirName sits next to .eksec_worktrees, never in it: the clean-up there deletes every folder that
// has no .git, and a job folder has none. No earlier version of nairid writes to it.
const jobFoldersDirName = ".eksec_jobs"

// AgentRepo is one repo of an agent and the clone nairid works in.
type AgentRepo struct {
	Name      RepoName
	ClonePath string
}

// JobFolders lays out the jobs of an agent with two or more repos: <root>/<job id>/<owner>/<repo>, a fresh
// worktree of each repo's clone, where root is <home>/.eksec_jobs/<namespace>. Make one per agent, at start,
// after the spare-folder pool.
//
// Locks, so that two jobs cannot wait on each other: a clone lock is always taken alone, never while mu or
// another clone lock is held. mu is held only to claim a job id, and in the clean-up to decide on and remove
// one folder; reading the saved jobs then takes the state's own lock, which never waits on mu.
// Each clone has its own lock, one mutex for fetching and for branches. With a pool, the home clone uses the
// pool's two instead, its repo lock to fetch or prune and its branch lock to add a worktree or delete a branch,
// because the pool resets that clone and makes branches in it.
type JobFolders struct {
	home            string
	namespace       string
	root            string
	clones          []jobFolderClone
	appState        *models.AppState
	diskUsedPercent func(path string) (int, error)

	mu     sync.Mutex
	making map[string]bool
}

type jobFolderClone struct {
	name     RepoName
	path     string
	git      *clients.GitClient
	repo     sync.Locker
	branches sync.Locker
}

type lockFuncs struct{ lock, unlock func() }

func (l lockFuncs) Lock()   { l.lock() }
func (l lockFuncs) Unlock() { l.unlock() }

func withLock(lock sync.Locker, step func() error) error {
	lock.Lock()
	defer lock.Unlock()
	return step()
}

// jobFoldersHome is the home the job folders go in: the agent user's in managed mode, as for worktrees.
func jobFoldersHome() (string, error) {
	if execUser := clients.AgentExecUser(); execUser != "" {
		return filepath.Join("/home", execUser), nil
	}
	return os.UserHomeDir()
}

// NewJobFolders sets up the job folders of an agent with these repos, home first. It writes nothing.
func (g *GitUseCase) NewJobFolders(repos []AgentRepo) (*JobFolders, error) {
	names := make([]RepoName, 0, len(repos))
	for _, repo := range repos {
		names = append(names, repo.Name)
	}
	if err := CheckAgentRepos(names); err != nil {
		return nil, err
	}
	repoContext := g.appState.GetRepositoryContext()
	homeClone := filepath.Clean(repoContext.RepoPath)
	if !repoContext.IsRepoMode || filepath.Clean(repos[0].ClonePath) != homeClone {
		return nil, errors.New("the first repo must be the home repo, the one nairid was started in")
	}
	home, err := jobFoldersHome()
	if err != nil {
		return nil, fmt.Errorf("failed to get the home folder for job folders: %w", err)
	}
	folders := &JobFolders{
		home:            home,
		namespace:       g.namespace,
		root:            filepath.Join(home, jobFoldersDirName, g.namespace),
		appState:        g.appState,
		diskUsedPercent: utils.DiskUsedPercent,
		making:          make(map[string]bool),
	}
	if err := folders.checkRootPath(); err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(repos))
	for _, repo := range repos {
		clonePath := repo.ClonePath
		if !filepath.IsAbs(clonePath) || filepath.Clean(clonePath) != clonePath || seen[strings.ToLower(clonePath)] {
			return nil, fmt.Errorf("the clone of %s must be a clean absolute folder of its own, not %q", repo.Name, clonePath)
		}
		seen[strings.ToLower(clonePath)] = true
		git := clients.NewGitClient()
		git.SetRepoPathProvider(func() string { return clonePath })
		clone := jobFolderClone{name: repo.Name, path: clonePath, git: git}
		if clonePath == homeClone && g.worktreePool != nil {
			clone.repo = lockFuncs{g.worktreePool.LockMainRepo, g.worktreePool.UnlockMainRepo}
			clone.branches = lockFuncs{g.worktreePool.LockBranches, g.worktreePool.UnlockBranches}
		} else {
			own := &sync.Mutex{}
			clone.repo, clone.branches = own, own
		}
		folders.clones = append(folders.clones, clone)
	}
	return folders, nil
}

// checkRootPath refuses any root but <home>/.eksec_jobs/<namespace>: never empty, /, the home folder or a
// folder nairid does not own.
func (f *JobFolders) checkRootPath() error {
	if !filepath.IsAbs(f.home) || filepath.Clean(f.home) != f.home || filepath.Dir(f.home) == f.home {
		return fmt.Errorf("refusing job folders in the home folder %q", f.home)
	}
	if f.namespace == "" || f.namespace == "." || f.namespace == ".." || f.namespace[0] == '-' ||
		strings.IndexFunc(f.namespace, notAllowedInRepoName) >= 0 || isWindowsDeviceName(f.namespace) {
		return fmt.Errorf("refusing job folders for the namespace %q", f.namespace)
	}
	if want := filepath.Join(f.home, jobFoldersDirName, f.namespace); f.root != want {
		return fmt.Errorf("refusing %q as the root of the job folders, which is %s", f.root, want)
	}
	return nil
}

// checkRoot also refuses a root reached through a link from the home folder. It returns the root with the
// links of the home folder's own path resolved. A root that does not exist gives fs.ErrNotExist.
func (f *JobFolders) checkRoot() (string, error) {
	if err := f.checkRootPath(); err != nil {
		return "", err
	}
	home, err := filepath.EvalSymlinks(f.home)
	if err != nil {
		return "", fmt.Errorf("failed to resolve the home folder %s: %w", f.home, err)
	}
	root, err := filepath.EvalSymlinks(f.root)
	if err != nil {
		return "", err
	}
	if root != filepath.Join(home, jobFoldersDirName, f.namespace) {
		return "", fmt.Errorf("refusing %s as the root of the job folders: it is reached through a link", f.root)
	}
	return root, nil
}

// openRoot opens the root so that nothing done through it can leave the root, also not through a link.
func openRoot(root string) (*os.Root, error) {
	opened, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	openedInfo, err := opened.Stat(".")
	if err == nil {
		var info fs.FileInfo
		info, err = os.Lstat(root)
		if err == nil && (!info.IsDir() || !os.SameFile(openedInfo, info)) {
			err = fmt.Errorf("refusing %s: it changed while it was opened", root)
		}
	}
	if err != nil {
		_ = opened.Close()
		return nil, err
	}
	return opened, nil
}

// MakeJobFolder makes the folder of a new job with two or more repos: a fresh worktree of every repo on
// branchName, never a spare folder of the pool. Call done once the job is saved, or given up: until then the
// clean-up leaves the folder alone. On an error nothing is left behind and there is no done to call.
func (f *JobFolders) MakeJobFolder(jobID, branchName string) (string, []models.JobRepo, func(), error) {
	if len(f.clones) < 2 {
		return "", nil, nil, fmt.Errorf("a job folder is only for two or more repos, not %d", len(f.clones))
	}
	if err := checkJobFolderName(jobID); err != nil {
		return "", nil, nil, err
	}
	if branchName == "" {
		return "", nil, nil, fmt.Errorf("job %s has no branch name for its folder", jobID)
	}
	if !f.claim(jobID) {
		return "", nil, nil, fmt.Errorf("the folder of job %s is being made", jobID)
	}
	var once sync.Once
	done := func() { once.Do(func() { f.release(jobID) }) }

	if job, saved := f.appState.GetJobData(jobID); saved && (job.BranchName != "" || job.WorktreePath != "" || len(job.Repos) > 0) {
		done()
		return "", nil, nil, fmt.Errorf("job %s already has its folder, and an open job keeps its layout", jobID)
	}
	folder, repos, err := f.makeJobFolder(jobID, branchName)
	if err != nil {
		done()
		return "", nil, nil, err
	}
	return folder, repos, done, nil
}

func (f *JobFolders) claim(jobID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := strings.ToLower(jobID)
	if f.making[key] {
		return false
	}
	f.making[key] = true
	return true
}

func (f *JobFolders) release(jobID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.making, strings.ToLower(jobID))
}

func (f *JobFolders) makeJobFolder(jobID, branchName string) (string, []models.JobRepo, error) {
	if err := clients.EnsureWorktreeBaseDir(f.root); err != nil {
		return "", nil, fmt.Errorf("failed to make the root of the job folders: %w", err)
	}
	if _, err := f.checkRoot(); err != nil {
		return "", nil, err
	}
	if f.diskAlmostFull() {
		return "", nil, ErrDiskAlmostFull
	}
	folder := filepath.Join(f.root, jobID)
	if _, err := os.Lstat(folder); err == nil {
		return "", nil, fmt.Errorf("job %s already has a folder at %s", jobID, folder)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", nil, fmt.Errorf("failed to check for a folder of job %s: %w", jobID, err)
	}

	made := make([]models.JobRepo, 0, len(f.clones))
	for _, clone := range f.clones {
		repo, err := clone.addWorktree(folder, branchName)
		if err == nil {
			made = append(made, repo)
			continue
		}
		if cleanupErr := f.removeMadeFolder(jobID, made); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("and what was made stays: %w", cleanupErr))
		}
		return "", nil, fmt.Errorf("failed to make the folder of job %s: %w", jobID, err)
	}
	log.Info("📁 Made the folder of job %s with %d repos: %s", jobID, len(made), folder)
	return folder, made, nil
}

// diskAlmostFull holds back a job's folders from 95% full. A disk that cannot be read holds nothing back.
func (f *JobFolders) diskAlmostFull() bool {
	usedPercent, err := f.diskUsedPercent(f.root)
	if err != nil {
		log.Warn("⚠️ Job folders: making them as usual, the disk check failed: %v", err)
		return false
	}
	if usedPercent < utils.DiskAlmostFullPercent {
		return false
	}
	log.Warn("⚠️ Job folders: the disk is %d%% full, so no job folder is made", usedPercent)
	return true
}

// addWorktree fetches the clone, never resets or cleans it, and adds the job's worktree from its default branch.
func (c jobFolderClone) addWorktree(folder, branchName string) (models.JobRepo, error) {
	var defaultBranch string
	err := withLock(c.repo, func() error {
		if err := c.git.FetchOrigin(); err != nil {
			return err
		}
		var err error
		defaultBranch, err = c.git.GetDefaultBranch()
		return err
	})
	if err != nil {
		return models.JobRepo{}, fmt.Errorf("repo %s: %w", c.name, err)
	}
	worktreePath := filepath.Join(folder, c.name.Owner(), c.name.Repo())
	if err := withLock(c.branches, func() error {
		return c.git.CreateWorktree(worktreePath, branchName, "origin/"+defaultBranch)
	}); err != nil {
		return models.JobRepo{}, fmt.Errorf("repo %s: %w", c.name, err)
	}
	return models.JobRepo{Repo: c.name.String(), ClonePath: c.path, WorktreePath: worktreePath, BranchName: branchName}, nil
}

// removeMadeFolder undoes a folder that could not be made whole. The branches were made from the default
// branch a moment ago, so deleting them loses nothing.
func (f *JobFolders) removeMadeFolder(jobID string, made []models.JobRepo) error {
	errs := []error{f.removeJobFolder(jobID)}
	for _, repo := range made {
		for _, clone := range f.clones {
			if clone.path != repo.ClonePath {
				continue
			}
			errs = append(errs,
				withLock(clone.repo, clone.git.PruneWorktrees),
				withLock(clone.branches, func() error { return clone.git.DeleteLocalBranch(repo.BranchName) }))
		}
	}
	return errors.Join(errs...)
}

// removeJobFolder deletes one job folder in the root and all in it. Nothing outside the root is deleted, and
// no link is followed: in managed mode it runs as the agent user, who owns what is in there.
func (f *JobFolders) removeJobFolder(name string) error {
	if err := checkJobFolderName(name); err != nil {
		return err
	}
	root, err := f.checkRoot()
	if err != nil {
		return err
	}
	if clients.AgentExecUser() != "" {
		return clients.RemoveRepoDirIn(root, name)
	}
	opened, err := openRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = opened.Close() }()
	return opened.RemoveAll(name)
}

// CleanupOrphanedJobFolders removes the job folders no job owns: no saved job, and none being made. It looks
// only in the root, deletes nothing while a lost state file holds clean-ups back, and keeps the branches, so
// commits that were never pushed stay in the clones.
func (f *JobFolders) CleanupOrphanedJobFolders() error {
	if hold := f.appState.CleanupHold(); hold != "" {
		log.Error("🛑 Skipping the job folder clean-up: %s", hold)
		return nil
	}
	root, err := f.checkRoot()
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	names, err := jobFolderNames(root)
	if err != nil {
		return err
	}

	var errs []error
	removed := 0
	for _, name := range names {
		gone, err := f.removeIfOrphaned(root, name)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to remove the job folder %s: %w", name, err))
			continue
		}
		if gone {
			removed++
		}
	}
	if removed > 0 {
		for _, clone := range f.clones {
			errs = append(errs, withLock(clone.repo, clone.git.PruneWorktrees))
		}
		log.Info("🧹 Removed %d job folders that no job owns", removed)
	}
	return errors.Join(errs...)
}

// jobFolderNames lists the folders in the root that a job id can name. Links and files are left out.
func jobFolderNames(root string) ([]string, error) {
	opened, err := openRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = opened.Close() }()
	dir, err := opened.Open(".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if entry.Type().IsDir() && checkJobFolderName(entry.Name()) == nil {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

// removeIfOrphaned decides and removes under mu: a job whose folder is being made claims it before the folder
// exists and keeps the claim until the job is saved, so no folder is taken away from a starting job.
func (f *JobFolders) removeIfOrphaned(root, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.making[strings.ToLower(name)] || f.ownedBySavedJob(root, name) {
		return false, nil
	}
	log.Info("🗑️ Removing the job folder %s: no job owns it", name)
	return true, f.removeJobFolder(name)
}

func (f *JobFolders) ownedBySavedJob(root, name string) bool {
	folders := []string{filepath.Join(f.root, name), filepath.Join(root, name)}
	for _, job := range f.appState.GetAllJobs() {
		if strings.EqualFold(job.JobID, name) {
			return true
		}
		paths := []string{job.WorktreePath}
		for _, repo := range job.Repos {
			paths = append(paths, repo.WorktreePath)
		}
		for _, path := range paths {
			for _, folder := range folders {
				if path != "" && isSameOrInside(folder, path) {
					return true
				}
			}
		}
	}
	return false
}

// isSameOrInside ignores case, so a folder is kept when a disk that ignores case could make the two one.
func isSameOrInside(folder, path string) bool {
	rel, err := filepath.Rel(strings.ToLower(folder), strings.ToLower(filepath.Clean(path)))
	return err == nil && filepath.IsLocal(rel)
}
