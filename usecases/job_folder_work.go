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

// FilesOutsideRepos lists, by their names in the job folder, what is in a job folder outside the folders of the
// job's repos: everything but the owner folders that hold them and the rules files as nairid wrote them. It
// reads the job folder from the home folder down and follows no link, so nothing outside it is looked at.
func (g *GitUseCase) FilesOutsideRepos(jobFolder string, repos []models.JobRepo) ([]string, error) {
	home, err := jobFoldersHome()
	if err != nil {
		return nil, err
	}
	folders := &JobFolders{home: home, namespace: g.namespace, root: filepath.Join(home, jobFoldersDirName, g.namespace)}
	name := filepath.Base(jobFolder)
	if filepath.Dir(jobFolder) != folders.root || checkJobFolderName(name) != nil {
		return nil, fmt.Errorf("%s is not a job folder of this agent", jobFolder)
	}
	root, _, err := folders.openJobsRoot()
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
	written := rulesFiles(repos)
	var outside []string
	for _, entry := range entries {
		if content, isRulesFile := written[entry.Name()]; isRulesFile && entry.Type().IsRegular() && holdsOnly(job, entry.Name(), content) {
			continue
		}
		repoNames, isOwner := reposOf[entry.Name()]
		if !isOwner || !entry.Type().IsDir() {
			outside = append(outside, entry.Name())
			continue
		}
		inOwner, err := entriesIn(job, entry.Name())
		if err != nil {
			outside = append(outside, entry.Name())
			continue
		}
		for _, inner := range inOwner {
			if !inner.Type().IsDir() || !slices.Contains(repoNames, inner.Name()) {
				outside = append(outside, entry.Name()+"/"+inner.Name())
			}
		}
	}
	slices.Sort(outside)
	return outside, nil
}

func entriesIn(dir *os.Root, name string) ([]fs.DirEntry, error) {
	opened, err := openDirIn(dir, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = opened.Close() }()
	return readDirIn(opened)
}
