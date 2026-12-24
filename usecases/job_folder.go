package usecases

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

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

// worktreesDirName holds the worktrees of jobs with one repo, as GetWorktreeBasePath makes them.
const worktreesDirName = ".eksec_worktrees"

// A later release makes new job folders and worktrees under these names. This one makes nothing there; it only
// goes on with, and cleans up, what is there after a rollback.
const (
	laterJobFoldersDirName = ".nairi_jobs"
	laterWorktreesDirName  = ".nairi_worktrees"
)

var allJobFoldersDirNames = []string{jobFoldersDirName, laterJobFoldersDirName}

// JobFolderFiles names the files nairid itself puts at the top of a job folder, next to the owner folders. The
// clean-up counts one as safe to lose only while it holds what nairid wrote.
var JobFolderFiles = []string{claudeRulesFile, agentsRulesFile}

// The rules files in a job folder only point at each repo's own: Claude Code reads CLAUDE.md and follows its
// imports, Codex and OpenCode read AGENTS.md.
const (
	claudeRulesFile = "CLAUDE.md"
	agentsRulesFile = "AGENTS.md"
)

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
// one folder; reading the saved jobs then takes the state's own lock, which never waits on mu. The clean-up
// looks at a folder's work before that, with no lock held.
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

	// The clones are the person's own folders, given with --repo, not clones nairid made.
	personsClones bool
	// Why a clone has no pre-push hook of nairid, by clone path, as the set-up found it.
	unguarded map[string]error

	mu     sync.Mutex
	making map[string]bool
	kept   map[string]bool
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
		return filepath.Join(agentHomesDir, execUser), nil
	}
	return os.UserHomeDir()
}

// JobFoldersRoot is the folder the job folders of this agent go in, <home>/.eksec_jobs/<namespace>.
func (g *GitUseCase) JobFoldersRoot() (string, error) {
	home, err := jobFoldersHome()
	if err != nil {
		return "", fmt.Errorf("failed to get the home folder for job folders: %w", err)
	}
	return filepath.Join(home, jobFoldersDirName, g.namespace), nil
}

// AllJobFoldersRoots is JobFoldersRoot, then the root a later release uses.
func (g *GitUseCase) AllJobFoldersRoots() ([]string, error) {
	home, err := jobFoldersHome()
	if err != nil {
		return nil, fmt.Errorf("failed to get the home folder for job folders: %w", err)
	}
	var roots []string
	for _, dirName := range allJobFoldersDirNames {
		roots = append(roots, filepath.Join(home, dirName, g.namespace))
	}
	return roots, nil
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
		kept:            make(map[string]bool),
	}
	if err := folders.checkRootPath(); err != nil {
		return nil, err
	}
	deletedIn, err := foldersNairidDeletesIn(home)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, 2*len(repos))
	for _, repo := range repos {
		clonePath := filepath.Clean(repo.ClonePath)
		resolved, err := filepath.EvalSymlinks(clonePath)
		if !filepath.IsAbs(clonePath) || err != nil || seen[strings.ToLower(clonePath)] || seen[strings.ToLower(resolved)] {
			return nil, fmt.Errorf("the clone of %s must be an existing absolute folder of its own, not %q", repo.Name, repo.ClonePath)
		}
		for _, folder := range deletedIn {
			if isSameOrInside(folder, clonePath) || isSameOrInside(folder, resolved) {
				return nil, fmt.Errorf("the clone of %s may not be in %s, where nairid deletes folders", repo.Name, folder)
			}
		}
		seen[strings.ToLower(clonePath)], seen[strings.ToLower(resolved)] = true, true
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
	folders.unguarded = folders.installPushGuards()
	return folders, nil
}

// installPushGuards puts nairid's pre-push hook into every clone a job folder holds a worktree of, by the
// rules InstallPushGuard has for the home clone. It gives why each clone without the hook has none.
func (f *JobFolders) installPushGuards() map[string]error {
	unguarded := map[string]error{}
	for _, clone := range f.clones {
		if err := installPushGuardIn(clone.git, clone.path); err != nil {
			unguarded[clone.path] = err
		}
	}
	return unguarded
}

// Unguarded gives, by clone path, why a clone got no pre-push hook of nairid when the job folders were set up.
func (f *JobFolders) Unguarded() map[string]error {
	return f.unguarded
}

// foldersNairidDeletesIn lists the folders in home that nairid's clean-ups delete in, also with links resolved.
// A home that does not exist holds no clone.
func foldersNairidDeletesIn(home string) ([]string, error) {
	resolvedHome, err := filepath.EvalSymlinks(home)
	if errors.Is(err, fs.ErrNotExist) {
		resolvedHome = home
	} else if err != nil {
		return nil, fmt.Errorf("failed to resolve the home folder %s: %w", home, err)
	}
	var folders []string
	for _, name := range []string{
		jobFoldersDirName, worktreesDirName, laterJobFoldersDirName, laterWorktreesDirName,
	} {
		folders = append(folders, filepath.Join(home, name), filepath.Join(resolvedHome, name))
		if resolved, err := filepath.EvalSymlinks(filepath.Join(home, name)); err == nil {
			folders = append(folders, resolved)
		}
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

// openJobsRoot opens the root from the home folder down, each folder inside the one before, so a link or
// anything but a plain folder at any level stops it. It returns the root and its path with the home folder's
// own links resolved. A root that does not exist gives fs.ErrNotExist.
func (f *JobFolders) openJobsRoot() (*os.Root, string, error) {
	return f.openJobsRootIn(jobFoldersDirName)
}

// openJobsRootIn is openJobsRoot for one of allJobFoldersDirNames.
func (f *JobFolders) openJobsRootIn(dirName string) (*os.Root, string, error) {
	if err := f.checkRootPath(); err != nil {
		return nil, "", err
	}
	path, err := filepath.EvalSymlinks(f.home)
	if err != nil {
		return nil, "", fmt.Errorf("failed to resolve the home folder %s: %w", f.home, err)
	}
	dir, err := openDir(path)
	if err != nil {
		return nil, "", err
	}
	for _, name := range []string{dirName, f.namespace} {
		next, err := openDirIn(dir, name)
		_ = dir.Close()
		if err != nil {
			return nil, "", err
		}
		dir, path = next, filepath.Join(path, name)
	}
	return dir, path, nil
}

// openDir opens the folder at path, which has no link in it, as a root.
func openDir(path string) (*os.Root, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	return openCheckedDir(path, info, func(dirOnly string) (*os.Root, error) { return os.OpenRoot(path + dirOnly) })
}

// openDirIn opens the folder name in parent as a root. Nothing done through it can leave it.
func openDirIn(parent *os.Root, name string) (*os.Root, error) {
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	return openCheckedDir(name, info, func(dirOnly string) (*os.Root, error) { return parent.OpenRoot(name + dirOnly) })
}

// openCheckedDir refuses a link or anything but a plain folder without following or opening it: opening a FIFO
// would wait for ever. "/." makes the open itself fail on anything but a folder, and the folder opened must
// be the one checked, not one put in its place since.
func openCheckedDir(name string, info fs.FileInfo, open func(dirOnly string) (*os.Root, error)) (*os.Root, error) {
	if !info.IsDir() {
		return nil, fmt.Errorf("refusing %s: it is not a plain folder", name)
	}
	opened, err := open(string(filepath.Separator) + ".")
	if err != nil {
		return nil, err
	}
	openedInfo, err := opened.Stat(".")
	if err == nil && !os.SameFile(openedInfo, info) {
		err = fmt.Errorf("refusing %s: it changed while it was opened", name)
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
	root, _, err := f.openJobsRoot()
	if err != nil {
		return "", nil, err
	}
	_ = root.Close()
	if f.diskAlmostFull() {
		return "", nil, ErrDiskAlmostFull
	}
	folder := filepath.Join(f.root, jobID)
	if err := clients.MakeNewRepoDir(folder); err != nil {
		return "", nil, fmt.Errorf("failed to make a new folder for job %s, it may have one: %w", jobID, err)
	}

	f.installPushGuards()
	made := make([]models.JobRepo, 0, len(f.clones))
	for _, clone := range f.clones {
		repo, err := clone.addWorktree(folder, branchName, f.personsClones)
		if err == nil {
			made = append(made, repo)
			continue
		}
		if cleanupErr := f.removeMadeFolder(jobID, made); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("and what was made stays: %w", cleanupErr))
		}
		return "", nil, fmt.Errorf("failed to make the folder of job %s: %w", jobID, err)
	}
	writeRulesFiles(folder, made)
	log.Info("📁 Made the folder of job %s with %d repos: %s", jobID, len(made), folder)
	return folder, made, nil
}

// writeRulesFiles puts the rules files in a new job folder, as the agent user. A name that is already taken,
// which only a git hook of a repo can have done, is left as it is: the job runs without that file.
func writeRulesFiles(folder string, repos []models.JobRepo) {
	for name, content := range rulesFiles(repos) {
		path := filepath.Join(folder, name)
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			log.Warn("⚠️ Not writing %s: something is already there", path)
			continue
		}
		if err := utils.ReplaceRepoFile(path, []byte(content), 0o644); err != nil {
			log.Warn("⚠️ Failed to write %s, the job runs without it: %v", path, err)
		}
	}
}

var repoCountWords = map[int]string{2: "two", 3: "three", 4: "four", 5: "five"}

// rulesFileTexts holds every text nairid has written into the rules files of a job folder, the one it writes now
// first. A text nairid stops writing stays in the list, so the clean-up still removes a folder an earlier version
// made.
var rulesFileTexts = []func(repos []models.JobRepo) map[string]string{rulesFiles}

func rulesFiles(repos []models.JobRepo) map[string]string {
	follow, read := "Follow all of them:", "Read all of them and follow them:"
	if len(repos) == 2 {
		follow, read = "Follow both:", "Read both and follow them:"
	}
	intro := "# Rules for this job folder\n\nThis folder holds " + repoCountWords[len(repos)] +
		" repositories. Each has its own rules file. "
	var imports, paths strings.Builder
	for _, repo := range repos {
		imports.WriteString("\n@" + repo.Repo + "/" + claudeRulesFile)
		paths.WriteString("\n- " + repo.Repo + "/" + agentsRulesFile)
	}
	return map[string]string{
		claudeRulesFile: intro + follow + "\n" + imports.String() + "\n",
		agentsRulesFile: intro + read + "\n" + paths.String() + "\n",
	}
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
func (c jobFolderClone) addWorktree(folder, branchName string, personsClone bool) (models.JobRepo, error) {
	defaultBranch, err := c.fetchDefaultBranch(personsClone)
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

// fetchDefaultBranch fetches the clone and gives origin's default branch. Into a person's own clone it fetches only
// that branch, and prunes nothing.
func (c jobFolderClone) fetchDefaultBranch(personsClone bool) (string, error) {
	var defaultBranch string
	err := withLock(c.repo, func() error {
		if personsClone {
			var err error
			if defaultBranch, err = c.git.GetDefaultBranchWithTimeout(); err != nil {
				return err
			}
			return c.git.FetchOriginBranch(defaultBranch)
		}
		if err := c.git.FetchOrigin(); err != nil {
			return err
		}
		var err error
		defaultBranch, err = c.git.GetDefaultBranchWithTimeout()
		return err
	})
	return defaultBranch, err
}

// removeMadeFolder undoes a folder that could not be made whole. This call made the folder new, and the
// branches from the default branch a moment ago, so deleting them loses nothing.
func (f *JobFolders) removeMadeFolder(jobID string, made []models.JobRepo) error {
	errs := []error{f.removeJobFolder(jobID)}
	for _, repo := range made {
		for _, clone := range f.clones {
			if clone.path != repo.ClonePath {
				continue
			}
			if f.personsClones {
				errs = append(errs, f.forgetJobWorktrees(clone, jobFoldersDirName, []string{jobID}))
				continue
			}
			errs = append(errs,
				withLock(clone.repo, clone.git.PruneWorktrees),
				withLock(clone.branches, func() error { return clone.git.DeleteLocalBranch(repo.BranchName) }))
		}
	}
	return errors.Join(errs...)
}

// forgetJobWorktrees forgets the worktrees clone has in the job folders names in dirName, which are gone. In a clone
// nairid made it prunes, as it always did. In a person's own clone it forgets only those worktrees, by path, and
// deletes the nairid/ branch of each unless it has commits that are not on GitHub.
func (f *JobFolders) forgetJobWorktrees(clone jobFolderClone, dirName string, names []string) error {
	if !f.personsClones {
		return withLock(clone.repo, clone.git.PruneWorktrees)
	}
	var branches []string
	err := withLock(clone.repo, func() error {
		worktrees, err := f.jobWorktrees(clone, dirName, names)
		if err != nil {
			return err
		}
		var errs []error
		for _, worktree := range worktrees {
			if strings.HasPrefix(worktree.Branch, "nairid/") {
				branches = append(branches, worktree.Branch)
			}
			errs = append(errs, clone.git.RemoveWorktree(worktree.Path))
		}
		return errors.Join(errs...)
	})
	if err != nil {
		return err
	}
	return withLock(clone.branches, func() error {
		var errs []error
		for _, branch := range branches {
			if err := clone.git.DeleteLocalBranch(branch); err != nil && !errors.Is(err, clients.ErrBranchNotOnGitHub) {
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	})
}

// jobWorktrees gives the worktrees of clone in the job folders names in dirName, as git has them registered.
func (f *JobFolders) jobWorktrees(clone jobFolderClone, dirName string, names []string) ([]clients.WorktreeInfo, error) {
	root := filepath.Join(f.home, dirName, f.namespace)
	resolvedRoot := root
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		resolvedRoot = resolved
	}
	paths := map[string]bool{}
	for _, name := range names {
		paths[filepath.Join(resolvedRoot, name, clone.name.Owner(), clone.name.Repo())] = true
		paths[filepath.Join(root, name, clone.name.Owner(), clone.name.Repo())] = true
	}
	all, err := clone.git.ListWorktrees()
	if err != nil {
		return nil, err
	}
	var worktrees []clients.WorktreeInfo
	for _, worktree := range all {
		if paths[worktree.Path] {
			worktrees = append(worktrees, worktree)
		}
	}
	return worktrees, nil
}

// removeJobFolder deletes one job folder in the root and all in it.
func (f *JobFolders) removeJobFolder(name string) error {
	root, rootPath, err := f.openJobsRoot()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return removeJobFolderIn(root, rootPath, name)
}

// removeJobFolderIn deletes the job folder name in root, whose path is rootPath, and all in it. Nothing outside
// the root is deleted, and no link is followed: in managed mode it runs as the agent user, who owns what is in
// there.
func removeJobFolderIn(root *os.Root, rootPath, name string) error {
	if err := checkJobFolderName(name); err != nil {
		return err
	}
	if clients.AgentExecUser() != "" {
		return clients.RemoveRepoDirIn(rootPath, name)
	}
	return root.RemoveAll(name)
}

// JobFolderCleanupTimeLimit bounds one pass of the job folder clean-up, which may ask GitHub once per kept repo
// folder. A var so tests can shorten it.
var JobFolderCleanupTimeLimit = 2 * time.Minute

// CleanupOrphanedJobFolders removes the job folders no job owns, no saved job and none being made, once all
// that is in them is known to be safe to lose. It looks only in the root, and deletes nothing while a lost
// state file holds clean-ups back. Any other folder is kept with its worktrees until someone removes it, and
// logged once per start. A pass that reaches JobFolderCleanupTimeLimit stops asking GitHub and keeps the folders
// it has not decided on, with one log line.
func (f *JobFolders) CleanupOrphanedJobFolders() error {
	if hold := f.appState.CleanupHold(); hold != "" {
		log.Error("🛑 Skipping the job folder clean-up: %s", hold)
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), JobFolderCleanupTimeLimit)
	defer cancel()
	var errs []error
	for _, dirName := range allJobFoldersDirNames {
		errs = append(errs, f.cleanupOrphanedJobFoldersIn(ctx, dirName))
	}
	return errors.Join(errs...)
}

func (f *JobFolders) cleanupOrphanedJobFoldersIn(ctx context.Context, dirName string) error {
	root, rootPath, err := f.openJobsRootIn(dirName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	names, err := jobFolderNames(root)
	if err != nil {
		return err
	}

	var errs []error
	var removed []string
	notLookedAt := 0
	for i, name := range names {
		if ctx.Err() != nil {
			notLookedAt = len(names) - i
			break
		}
		gone, err := f.removeIfOrphaned(ctx, root, rootPath, name)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to remove the job folder %s: %w", name, err))
			continue
		}
		if gone {
			removed = append(removed, name)
		}
	}
	if ctx.Err() != nil {
		log.Warn("⏱️ The job folder clean-up reached its time limit of %s and stopped asking GitHub. "+
			"It kept the folders it could not decide on, and %d it did not look at, until the next clean-up",
			JobFolderCleanupTimeLimit, notLookedAt)
	}
	if len(removed) > 0 {
		for _, clone := range f.clones {
			errs = append(errs, f.forgetJobWorktrees(clone, dirName, removed))
		}
		log.Info("🧹 Removed %d job folders that no job owns", len(removed))
	}
	return errors.Join(errs...)
}

// jobFolderNames lists the folders in the root that a job id can name. Links and files are left out.
func jobFolderNames(root *os.Root) ([]string, error) {
	entries, err := readDirIn(root)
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

// readDirIn lists dir without following a link or opening anything in it.
func readDirIn(dir *os.Root) ([]fs.DirEntry, error) {
	opened, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = opened.Close() }()
	return opened.ReadDir(-1)
}

// removeIfOrphaned looks at the folder's work with no lock held, then decides again and removes under mu: a job
// whose folder is being made claims it before the folder exists and keeps the claim until the job is saved, so
// no folder is taken away from a starting job.
func (f *JobFolders) removeIfOrphaned(ctx context.Context, root *os.Root, rootPath, name string) (bool, error) {
	if f.owned(rootPath, name) {
		return false, nil
	}
	if why := f.notSafeToLose(ctx, root, rootPath, name); why != "" {
		if f.firstKeep(name) {
			log.Warn("⚠️ Keeping the job folder %s that no job owns: %s. It stays until someone removes it. "+
				"Its files take %s", name, why, sizeOnDisk(root, name))
		}
		return false, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ownedLocked(rootPath, name) {
		return false, nil
	}
	log.Info("🗑️ Removing the job folder %s: no job owns it, and all its work is on GitHub", name)
	return true, removeJobFolderIn(root, rootPath, name)
}

// notSafeToLose walks what is on disk in the job folder name and says why it is not all safe to lose. Safe are
// only the rules files as nairid writes them for the agent's repos, plain files that hold those bytes and
// nothing else, and the repo folders of the agent's repos, each in its owner folder, with all their work on
// GitHub (see workNotOnGitHub, the only step that may ask GitHub) and no git repository of their own inside
// them, at any depth. A repo folder that is not there holds nothing. Anything else, or anything that cannot be
// looked at, is not safe.
func (f *JobFolders) notSafeToLose(ctx context.Context, root *os.Root, rootPath, name string) string {
	job, err := openDirIn(root, name)
	if err != nil {
		return "it could not be opened as a plain folder"
	}
	defer func() { _ = job.Close() }()
	entries, err := readDirIn(job)
	if err != nil {
		return "it could not be listed"
	}
	repos := f.jobRepoNames()
	for _, entry := range entries {
		if slices.Contains(JobFolderFiles, entry.Name()) {
			if !entry.Type().IsRegular() || !holdsATextNairidWrote(job, entry.Name(), repos) {
				return "it holds a rules file that is not the one nairid wrote"
			}
			continue
		}
		if why := f.ownerNotSafeToLose(ctx, job, filepath.Join(rootPath, name), entry.Name()); why != "" {
			return why
		}
	}
	return ""
}

// jobRepoNames are the repos of a job folder of the agent, as the rules files name them.
func (f *JobFolders) jobRepoNames() []models.JobRepo {
	repos := make([]models.JobRepo, 0, len(f.clones))
	for _, clone := range f.clones {
		repos = append(repos, models.JobRepo{Repo: clone.name.String()})
	}
	return repos
}

// holdsOnly says whether name in dir is a plain file that holds content and nothing else. It opens nothing but
// a plain file of that size, and a FIFO put there since does not make it wait.
func holdsATextNairidWrote(dir *os.Root, name string, repos []models.JobRepo) bool {
	for _, text := range rulesFileTexts {
		if holdsOnly(dir, name, text(repos)[name]) {
			return true
		}
	}
	return false
}

func holdsOnly(dir *os.Root, name, content string) bool {
	info, err := dir.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(content)) {
		return false
	}
	file, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(len(content))+1))
	return err == nil && string(data) == content
}

// ownerNotSafeToLose looks at the owner folder owner in the job folder job, whose path is jobPath. Only names
// of the agent's repos go in the reason: a name the agent made could hold anything.
func (f *JobFolders) ownerNotSafeToLose(ctx context.Context, job *os.Root, jobPath, owner string) string {
	const unknown = "it holds something that is neither a repo folder of the agent nor a file nairid puts there"
	var repos []RepoName
	for _, clone := range f.clones {
		if clone.name.Owner() == owner {
			repos = append(repos, clone.name)
		}
	}
	if len(repos) == 0 {
		return unknown
	}
	dir, err := openDirIn(job, owner)
	if err != nil {
		return unknown
	}
	defer func() { _ = dir.Close() }()
	entries, err := readDirIn(dir)
	if err != nil {
		return "an owner folder could not be listed"
	}
	for _, entry := range entries {
		at := slices.IndexFunc(repos, func(repo RepoName) bool { return repo.Repo() == entry.Name() })
		if at < 0 {
			return unknown
		}
		repo, err := openDirIn(dir, entry.Name())
		if err != nil {
			return fmt.Sprintf("the repo folder of %s is not a plain folder", repos[at])
		}
		nested, err := nestedRepos(repo)
		_ = repo.Close()
		if err != nil {
			return fmt.Sprintf("the repo folder of %s could not be looked through", repos[at])
		}
		if len(nested) > 0 {
			return fmt.Sprintf("the repo folder of %s holds a git repository of its own, whose commits may not be on GitHub", repos[at])
		}
		why, err := f.workNotOnGitHub(ctx, repos[at], filepath.Join(jobPath, owner, entry.Name()))
		if err != nil {
			return fmt.Sprintf("the repo folder of %s could not be looked at by git", repos[at])
		}
		if why != "" {
			return fmt.Sprintf("the repo folder of %s %s", repos[at], why)
		}
	}
	return ""
}

// Why the commits of a repo folder whose branch is gone from origin do not count as on GitHub. They name no
// file, so they can go in a log.
const (
	commitsInNoMergedPR = clients.CommitsNotOnGitHub + ", and no merged PR of its branch holds them"
	mergedPRNotLookedUp = clients.CommitsNotOnGitHub + ", and GitHub could not be asked for a merged PR of its branch"
)

// workNotOnGitHub is clients.WorkNotOnGitHub for the repo folder dir of repo, where the commits of a merged PR of
// the folder's branch count as on GitHub too, once that branch is gone from origin: a squash merge gives the
// default branch new commits, and the fetch that prunes drops the deleted branch, but GitHub keeps the PR's
// last commit. GitHub is asked only then, and not once ctx has ended.
func (f *JobFolders) workNotOnGitHub(ctx context.Context, repo RepoName, dir string) (string, error) {
	why, err := clients.WorkNotOnGitHub(dir)
	if err != nil || why != clients.CommitsNotOnGitHub {
		return why, err
	}
	at := slices.IndexFunc(f.clones, func(clone jobFolderClone) bool { return clone.name == repo })
	branch, err := clients.BranchNotOnOrigin(dir)
	if err != nil || branch == "" || at < 0 {
		return why, nil
	}
	if ctx.Err() != nil {
		return mergedPRNotLookedUp, nil
	}
	pullRequests, err := f.clones[at].git.PullRequestsOfBranchWithin(ctx, dir, branch)
	if err != nil {
		return mergedPRNotLookedUp, nil
	}
	var lastCommits []string
	for _, pullRequest := range pullRequests {
		if pullRequest.State == "merged" {
			lastCommits = append(lastCommits, pullRequest.HeadCommit)
		}
	}
	if len(lastCommits) == 0 {
		return commitsInNoMergedPR, nil
	}
	why, err = clients.WorkNotOnGitHub(dir, lastCommits...)
	if err == nil && why == clients.CommitsNotOnGitHub {
		return commitsInNoMergedPR, nil
	}
	return why, err
}

// sizeOnDisk is how much the files in the job folder name in root take, for a log line. It follows no link, and
// says "at least" when part of the folder could not be read.
func sizeOnDisk(root *os.Root, name string) string {
	var size int64
	complete := true
	walkErr := fs.WalkDir(root.FS(), name, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			complete = false
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			complete = false
			return nil
		}
		size += info.Size()
		return nil
	})
	const megabyte = 1 << 20
	megabytes := (size + megabyte - 1) / megabyte
	if walkErr != nil || !complete {
		return fmt.Sprintf("at least %d MB", megabytes)
	}
	return fmt.Sprintf("%d MB", megabytes)
}

// firstKeep says whether the folder name is kept for the first time since nairid started.
func (f *JobFolders) firstKeep(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.kept[name] {
		return false
	}
	f.kept[name] = true
	return true
}

func (f *JobFolders) owned(rootPath, name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ownedLocked(rootPath, name)
}

func (f *JobFolders) ownedLocked(rootPath, name string) bool {
	return f.making[strings.ToLower(name)] || f.ownedBySavedJob(rootPath, name)
}

func (f *JobFolders) ownedBySavedJob(rootPath, name string) bool {
	folders := []string{filepath.Join(rootPath, name)}
	for _, dirName := range allJobFoldersDirNames {
		folders = append(folders, filepath.Join(f.home, dirName, f.namespace, name))
	}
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
