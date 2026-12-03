package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"nairid/clients"
	"nairid/core/log"
	"nairid/handlers"
	"nairid/usecases"
	"nairid/utils"
)

// repoFolder is a folder given with --repo, when --repo is given two or more times.
type repoFolder struct {
	flag string // as the person typed it
	path string // as nairid works in it, made as for the home repo
	name usecases.RepoName
}

func (f repoFolder) String() string { return typedRepoFlag(f.flag) }

func typedRepoFlag(flag string) string { return `--repo "` + flag + `"` }

// homeRepoFlag is the first --repo, the home repo, which names the agent unless NAIRI_AGENT_ID is set. Without
// --repo it is empty, as before.
func homeRepoFlag(repoFlags []string) string {
	if len(repoFlags) == 0 {
		return ""
	}
	return repoFlags[0]
}

// checkRepoFolders checks every folder of a start with two or more --repo and returns them, the home repo
// first. It reads only, on this machine: it asks no network and changes nothing, in any folder. With no --repo
// or one it runs nothing, so that start is as before, also with a repo that is not on github.com. A hosted
// agent's key takes one --repo: the backend gives it its other repos.
func checkRepoFolders(repoFlags []string, hostedKey bool) ([]repoFolder, error) {
	if len(repoFlags) < 2 {
		return nil, nil
	}
	if len(repoFlags) > usecases.MaxAgentRepos {
		return nil, fmt.Errorf("an agent can have at most %d GitHub repositories: give --repo at most %d times, not %d",
			usecases.MaxAgentRepos, usecases.MaxAgentRepos, len(repoFlags))
	}
	if hostedKey {
		return nil, errors.New("nairid with a hosted agent's key takes one --repo: a hosted agent gets its other repositories from Nairi")
	}
	folders := make([]repoFolder, 0, len(repoFlags))
	for _, flag := range repoFlags {
		folder, err := checkRepoFolder(flag)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", typedRepoFlag(flag), err)
		}
		if err := checkRepoFolderAgainst(folders, folder); err != nil {
			return nil, err
		}
		folders = append(folders, folder)
	}
	if err := usecases.CheckAgentRepos(repoFolderNames(folders)); err != nil {
		return nil, fmt.Errorf("the --repo folders cannot be used together: %w", err)
	}
	names := make([]string, 0, len(folders))
	for _, folder := range folders {
		names = append(names, folder.name.String())
	}
	log.Info("📦 %d repositories from --repo, the home repository first: %s", len(folders), strings.Join(names, ", "))
	return folders, nil
}

// checkRepoFolder checks that the folder exists and is the top folder of a git repository whose origin is on
// github.com, as nairid names it for the home repo.
func checkRepoFolder(flag string) (repoFolder, error) {
	if flag == "" {
		return repoFolder{}, errors.New("the folder is missing")
	}
	path, err := absoluteRepoPath(flag)
	if err != nil {
		return repoFolder{}, err
	}
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return repoFolder{}, fmt.Errorf("the folder %s does not exist", path)
	case err != nil:
		return repoFolder{}, fmt.Errorf("the folder %s cannot be read: %w", path, err)
	case !info.IsDir():
		return repoFolder{}, fmt.Errorf("%s is not a folder", path)
	}

	git := clients.NewGitClient()
	git.SetRepoPathProvider(func() string { return path })
	if git.IsGitRepository() != nil {
		return repoFolder{}, fmt.Errorf("the folder %s is not a git repository", path)
	}
	if git.IsGitRepositoryRoot() != nil {
		return repoFolder{}, notTheTopFolder(path)
	}
	if gitData, err := os.Lstat(filepath.Join(path, ".git")); err != nil || !gitData.IsDir() {
		return repoFolder{}, fmt.Errorf("the folder %s is a linked worktree, or keeps its git data in another folder. "+
			"nairid guards only a main clone against a push to the default branch: give the folder of the main clone instead", path)
	}
	if _, err := git.GetRemoteURL(); err != nil {
		return repoFolder{}, errors.New("the repository has no remote called origin")
	}
	identifier, err := git.GetRepositoryIdentifier()
	if err != nil {
		return repoFolder{}, errors.New(
			"nairid cannot read the address of the repository's origin: give it as https://github.com/owner/repo or git@github.com:owner/repo")
	}
	if !strings.HasPrefix(strings.ToLower(identifier), "github.com/") {
		return repoFolder{}, errors.New(
			"the repository's origin is not on github.com. When --repo is given more than once, every repository must be on github.com")
	}
	name, err := usecases.ParseRepoName(identifier)
	if err != nil {
		return repoFolder{}, fmt.Errorf("the repository's origin on github.com cannot be used: %w", err)
	}
	return repoFolder{flag: flag, path: path, name: name}, nil
}

// notTheTopFolder says why a git repository at path fails the top-folder check, which is the home repo's.
func notTheTopFolder(path string) error {
	if info, err := os.Lstat(path); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		if target, err := filepath.EvalSymlinks(path); err == nil {
			return fmt.Errorf("%s is a link: give the folder it leads to, %s, instead", path, target)
		}
	}
	if trimmed := strings.TrimRight(path, "/"); trimmed != path && trimmed != "" {
		return fmt.Errorf("give the folder without the slash at the end: %s", trimmed)
	}
	if _, err := os.Lstat(filepath.Join(path, ".git")); errors.Is(err, fs.ErrNotExist) {
		if head, err := os.Stat(filepath.Join(path, "HEAD")); err == nil && head.Mode().IsRegular() {
			return fmt.Errorf("the folder %s is a bare repository, which has no files to work in: give a clone with files instead", path)
		}
	}
	return fmt.Errorf("the folder %s is not the top folder of its git repository", path)
}

// checkRepoFolderAgainst refuses a folder whose repo an earlier --repo already gives, or whose owner is not the
// home repo's, also when only spelled in another case.
func checkRepoFolderAgainst(earlier []repoFolder, folder repoFolder) error {
	for _, other := range earlier {
		if strings.EqualFold(other.name.String(), folder.name.String()) {
			return fmt.Errorf("%s and %s are both the repository %s: give each repository once", other, folder, folder.name)
		}
	}
	if len(earlier) > 0 && !strings.EqualFold(earlier[0].name.Owner(), folder.name.Owner()) {
		return fmt.Errorf("%s is the repository %s, of another owner than the first --repo, %s: all repositories of one agent must have one owner",
			folder, folder.name, earlier[0].name)
	}
	if len(earlier) > 0 && earlier[0].name.Owner() != folder.name.Owner() {
		return fmt.Errorf("%s spells the owner %s, and the first --repo spells it %s: spell it the same way in the origin of every repository",
			folder, folder.name.Owner(), earlier[0].name.Owner())
	}
	return nil
}

func repoFolderNames(folders []repoFolder) []usecases.RepoName {
	names := make([]usecases.RepoName, 0, len(folders))
	for _, folder := range folders {
		names = append(names, folder.name)
	}
	return names
}

// lockOtherRepoFolders takes the lock of each --repo folder after the home one, as nairid does for the home
// one: one nairid per folder. The lock file is in the temp folder, never in the repository. The folder nairid
// starts in is locked already.
func lockOtherRepoFolders(folders []repoFolder, cwd string) ([]*utils.DirLock, error) {
	if len(folders) < 2 {
		return nil, nil
	}
	var locks []*utils.DirLock
	for _, folder := range folders[1:] {
		if folder.path == cwd {
			continue
		}
		lock, err := utils.NewDirLock(folder.path)
		if err == nil {
			err = lock.TryLock()
		}
		if errors.Is(err, utils.ErrDirLocked) {
			err = errors.New("another nairid is already running with this folder")
		}
		if err != nil {
			unlockRepoFolders(locks)
			return nil, fmt.Errorf("%s: %w", folder, err)
		}
		locks = append(locks, lock)
	}
	return locks, nil
}

func unlockRepoFolders(locks []*utils.DirLock) {
	for _, lock := range locks {
		if err := lock.Unlock(); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: Failed to release repository lock: %v\n", err)
		}
	}
}

// checkOtherReposReadable checks, after the home repo's own checks, that each other --repo repository can be
// read on GitHub, as the home one is: git ls-remote, stopped after 10 seconds each. It asks no password and
// changes nothing.
func checkOtherReposReadable(folders []repoFolder) error {
	if len(folders) < 2 {
		return nil
	}
	for _, folder := range folders[1:] {
		git := clients.NewGitClient()
		path := folder.path
		git.SetRepoPathProvider(func() string { return path })
		if err := git.ValidateRemoteAccess(); err != nil {
			return fmt.Errorf("%s: %s", folder, clients.RedactURLCredentials(err.Error()))
		}
	}
	return nil
}

// startJobFoldersInRepoFolders gives every new job of an agent started with two or more --repo a job folder,
// made from those folders. They are the person's own: nairid never clones, resets or cleans them.
func startJobFoldersInRepoFolders(
	gitUseCase *usecases.GitUseCase, setJobFolders func(handlers.JobFolderMaker), folders []repoFolder,
) *usecases.AgentJobFolders {
	if len(folders) < 2 {
		return nil
	}
	jobFolders := gitUseCase.NewAgentJobFolders(agentReposIn(folders), func() usecases.ClonesState { return usecases.ClonesReady })
	jobFolders.UseThePersonsClones()
	setJobFolders(jobFolders)
	return jobFolders
}

// guardRepoFolders runs the job folders' own checks on the --repo folders, after all other checks of the start,
// so a folder they cannot use stops it with nothing written. Then each folder gets nairid's pre-push hook, by the
// rules the home repo gets it by, and each folder that cannot have it is named in one line.
func guardRepoFolders(gitUseCase *usecases.GitUseCase, folders []repoFolder) error {
	if len(folders) < 2 {
		return nil
	}
	jobFolders, err := gitUseCase.NewJobFolders(agentReposIn(folders))
	if err != nil {
		return fmt.Errorf("the --repo folders cannot hold jobs: %w", err)
	}
	unguarded := jobFolders.Unguarded()
	for _, folder := range folders {
		if why, ok := unguarded[filepath.Clean(folder.path)]; ok {
			log.Warn("⚠️ %s: nairid does not stop a push to the default branch from this repository, because %v", folder, why)
		}
	}
	return nil
}

func agentReposIn(folders []repoFolder) []usecases.AgentRepo {
	repos := make([]usecases.AgentRepo, 0, len(folders))
	for _, folder := range folders {
		repos = append(repos, usecases.AgentRepo{Name: folder.name, ClonePath: folder.path})
	}
	return repos
}

// absoluteRepoPath is a --repo folder as nairid works in it: an absolute path as it is given, a relative one
// joined to the folder nairid starts in.
func absoluteRepoPath(repoPath string) (string, error) {
	if filepath.IsAbs(repoPath) {
		return repoPath, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("failed to get current working directory: %w", err)
	}
	return filepath.Join(cwd, repoPath), nil
}
