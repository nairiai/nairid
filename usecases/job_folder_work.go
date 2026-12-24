package usecases

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"nairid/clients"
	"nairid/models"
)

// CheckJobRepoFolder says why nairid may not save from the folder of one repo of a job laid out in a job folder:
// every folder from the job folder down to it must be a plain folder, not a link, and git must find there a
// worktree of that repo's own clone. So the work of another job, or of another repo, is never saved for this one.
func CheckJobRepoFolder(jobFolder string, repo models.JobRepo) error {
	inside, err := filepath.Rel(jobFolder, repo.WorktreePath)
	if err != nil || inside == "." || !filepath.IsLocal(inside) {
		return fmt.Errorf("the folder of %s is not in its job folder", repo.Repo)
	}
	path := jobFolder
	for _, part := range append([]string{"."}, strings.Split(inside, string(filepath.Separator))...) {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("the folder of %s cannot be looked at: %w", repo.Repo, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("the folder of %s is reached through something that is not a plain folder", repo.Repo)
		}
	}
	top, common, err := worktreeOf(repo.WorktreePath)
	if err != nil {
		return fmt.Errorf("git finds no repository in the folder of %s: %w", repo.Repo, err)
	}
	cloneCommon, err := commonDirOfClone(repo.ClonePath)
	if err != nil {
		return fmt.Errorf("the clone of %s cannot be looked at: %w", repo.Repo, err)
	}
	folder, err := filepath.EvalSymlinks(repo.WorktreePath)
	if err != nil || top != folder || common != cloneCommon {
		return fmt.Errorf("the folder of %s is not a worktree of its clone", repo.Repo)
	}
	return nil
}

// worktreeOf asks git, in dir, for the top folder of the worktree it finds there and the git folder its clone
// shares, both with links resolved.
func worktreeOf(dir string) (top, common string, err error) {
	out, err := clients.NewGitClient().ExecInDir(dir, "rev-parse", "--show-toplevel", "--git-common-dir")
	if err != nil {
		return "", "", err
	}
	lines := strings.Split(out, "\n")
	if len(lines) != 2 {
		return "", "", errors.New("git did not name the worktree and its git folder")
	}
	common = lines[1]
	if !filepath.IsAbs(common) {
		common = filepath.Join(dir, common)
	}
	if top, err = filepath.EvalSymlinks(filepath.FromSlash(lines[0])); err != nil {
		return "", "", err
	}
	if common, err = filepath.EvalSymlinks(filepath.FromSlash(common)); err != nil {
		return "", "", err
	}
	return top, common, nil
}

// cloneCommonDirs: a clone's git folder does not move while nairid runs.
var cloneCommonDirs sync.Map

func commonDirOfClone(clonePath string) (string, error) {
	if common, known := cloneCommonDirs.Load(clonePath); known {
		return common.(string), nil
	}
	_, common, err := worktreeOf(clonePath)
	if err != nil {
		return "", err
	}
	cloneCommonDirs.Store(clonePath, common)
	return common, nil
}

// BranchIsOnGitHub says, without asking GitHub, whether the clone of dir knows origin to have branch: it was
// pushed, or fetched, by nairid or by the agent.
func (g *GitUseCase) BranchIsOnGitHub(dir, branch string) bool {
	return g.gitClient.OriginHasBranchIn(dir, branch)
}

// FilesOutsideRepos lists, by their names in the job folder, what is in a job folder outside the job's repos:
// everything but the owner folders that hold the repo folders and the rules files as nairid wrote them, and,
// inside a repo folder, each folder that holds a git repository of its own, such as one the agent made there or
// a worktree it added: a save of the repo does not take that repository's commits to GitHub. It reads the job
// folder from the home folder down and follows no link, so nothing outside it is looked at. What it could not
// look at is left out and makes the error, next to the names it found.
func (g *GitUseCase) FilesOutsideRepos(jobFolder string, repos []models.JobRepo) ([]string, error) {
	home, err := jobFoldersHome()
	if err != nil {
		return nil, err
	}
	folders := &JobFolders{home: home, namespace: g.namespace, root: filepath.Join(home, jobFoldersDirName, g.namespace)}
	name := filepath.Base(jobFolder)
	at := slices.IndexFunc(allJobFoldersDirNames, func(dirName string) bool {
		return filepath.Dir(jobFolder) == filepath.Join(home, dirName, g.namespace)
	})
	if at < 0 || checkJobFolderName(name) != nil {
		return nil, fmt.Errorf("%s is not a job folder of this agent", jobFolder)
	}
	root, _, err := folders.openJobsRootIn(allJobFoldersDirNames[at])
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	job, err := openDirIn(root, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = job.Close() }()
	entries, err := readDirIn(job)
	if err != nil {
		return nil, err
	}

	reposOf := make(map[string][]string, len(repos))
	for _, repo := range repos {
		owner, repoName, _ := strings.Cut(repo.Repo, "/")
		reposOf[owner] = append(reposOf[owner], repoName)
	}
	var outside []string
	var errs []error
	for _, entry := range entries {
		if slices.Contains(JobFolderFiles, entry.Name()) && entry.Type().IsRegular() && holdsATextNairidWrote(job, entry.Name(), repos) {
			continue
		}
		repoNames, isOwner := reposOf[entry.Name()]
		if !isOwner || !entry.Type().IsDir() {
			outside = append(outside, entry.Name())
			continue
		}
		names, err := outsideReposOfOwner(job, entry.Name(), repoNames)
		outside = append(outside, names...)
		errs = append(errs, err)
	}
	slices.Sort(outside)
	return outside, errors.Join(errs...)
}

// outsideReposOfOwner is FilesOutsideRepos for the owner folder owner, whose repos are repoNames.
func outsideReposOfOwner(job *os.Root, owner string, repoNames []string) ([]string, error) {
	dir, err := openDirIn(job, owner)
	if err != nil {
		return []string{owner}, nil
	}
	defer func() { _ = dir.Close() }()
	entries, err := readDirIn(dir)
	if err != nil {
		return []string{owner}, nil
	}
	var outside []string
	var errs []error
	for _, entry := range entries {
		if !entry.Type().IsDir() || !slices.Contains(repoNames, entry.Name()) {
			outside = append(outside, owner+"/"+entry.Name())
			continue
		}
		repo, err := openDirIn(dir, entry.Name())
		if err != nil {
			errs = append(errs, fmt.Errorf("the repo folder %s/%s could not be opened: %w", owner, entry.Name(), err))
			continue
		}
		nested, err := nestedRepos(repo)
		_ = repo.Close()
		if err != nil {
			errs = append(errs, fmt.Errorf("the repo folder %s/%s could not be looked through: %w", owner, entry.Name(), err))
		}
		for _, path := range nested {
			outside = append(outside, owner+"/"+entry.Name()+"/"+path)
		}
	}
	return outside, errors.Join(errs...)
}

// nestedRepos lists, as slash paths in dir, the folders at any depth below dir that hold a .git of their own: a
// folder, a file or a link. dir's own .git is not one. It follows no link and looks inside neither a .git nor a
// repository it found.
func nestedRepos(dir *os.Root) ([]string, error) {
	var found []string
	err := fs.WalkDir(dir.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() || path == "." {
			return nil
		}
		if entry.Name() == ".git" {
			return fs.SkipDir
		}
		if _, err := dir.Lstat(filepath.Join(filepath.FromSlash(path), ".git")); err == nil {
			found = append(found, path)
			return fs.SkipDir
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	})
	return found, err
}
