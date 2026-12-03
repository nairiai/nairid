package usecases

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"nairid/clients"
	"nairid/core/log"
	"nairid/models"
)

// ErrReposBeingCloned means the agent's other repos are still being cloned, so no job folder was made yet.
var ErrReposBeingCloned = errors.New("the agent's other repos are still being cloned")

// ErrReposNotCloned means a clone of the agent's other repos cannot be used until nairid restarts.
var ErrReposNotCloned = errors.New("the agent's other repos could not all be cloned")

// ErrJobFolderKept means the job has a folder from a start that did not finish, and it holds something that is
// not known to be safe to lose. It stays as it is, and no folder is made.
var ErrJobFolderKept = errors.New("the job's folder from an earlier start holds something not known to be safe to lose")

// AgentJobFolders gives every new job of an agent with two or more repos its job folder. The folders are set
// up once all the clones are there.
type AgentJobFolders struct {
	git         *GitUseCase
	repos       []AgentRepo
	clonesState func() ClonesState

	personsClones bool

	mu      sync.Mutex
	folders *JobFolders
}

// NewAgentJobFolders is for an agent with these repos, home first. clonesState says when the clones of the
// others are there to use.
func (g *GitUseCase) NewAgentJobFolders(repos []AgentRepo, clonesState func() ClonesState) *AgentJobFolders {
	return &AgentJobFolders{git: g, repos: repos, clonesState: clonesState}
}

// UseThePersonsClones says the clones are the person's own folders, given with --repo, not clones nairid made: a
// job fetches only the default branch into them and prunes nothing, and a job folder that goes takes only its own
// worktrees with it. Call it before the first job.
func (a *AgentJobFolders) UseThePersonsClones() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.personsClones = true
}

// HasRepos says whether the agent has every repo of a job.
func (a *AgentJobFolders) HasRepos(jobRepos []models.JobRepo) bool {
	for _, jobRepo := range jobRepos {
		if !slices.ContainsFunc(a.repos, func(repo AgentRepo) bool {
			return repo.Name.String() == jobRepo.Repo && filepath.Clean(repo.ClonePath) == jobRepo.ClonePath
		}) {
			return false
		}
	}
	return true
}

// MakeJobFolder makes the folder of a new job on a new branch. It gives ErrReposBeingCloned, ErrReposNotCloned
// or ErrDiskAlmostFull, with nothing made, when the job cannot start now. Call done as for
// JobFolders.MakeJobFolder.
func (a *AgentJobFolders) MakeJobFolder(jobID string) (string, []models.JobRepo, func(), error) {
	folders, err := a.jobFolders()
	if err != nil {
		return "", nil, nil, err
	}
	if folders.diskAlmostFull() {
		return "", nil, nil, ErrDiskAlmostFull
	}
	branchName, err := a.git.generateRandomBranchName()
	if err != nil {
		return "", nil, nil, err
	}
	if err := folders.clearHalfMadeFolder(jobID); err != nil {
		return "", nil, nil, err
	}
	return folders.MakeJobFolder(jobID, branchName)
}

// CleanupOrphanedJobFolders runs the clean-up of the job folders once the clones are there.
func (a *AgentJobFolders) CleanupOrphanedJobFolders() error {
	folders, err := a.jobFolders()
	if errors.Is(err, ErrReposBeingCloned) || errors.Is(err, ErrReposNotCloned) {
		return nil
	}
	if err != nil {
		return err
	}
	return folders.CleanupOrphanedJobFolders()
}

func (a *AgentJobFolders) jobFolders() (*JobFolders, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.folders != nil {
		return a.folders, nil
	}
	switch a.clonesState() {
	case ClonesBeingMade:
		return nil, ErrReposBeingCloned
	case ClonesNotMade:
		return nil, ErrReposNotCloned
	}
	folders, err := a.git.NewJobFolders(a.repos)
	if err != nil {
		return nil, err
	}
	folders.personsClones = a.personsClones
	a.folders = folders
	return folders, nil
}

// clearHalfMadeFolder removes the folder a job left when nairid stopped while making it, before the job was
// saved, once all in it is known to be safe to lose. Anything else stays, and gives ErrJobFolderKept.
func (f *JobFolders) clearHalfMadeFolder(jobID string) error {
	if _, saved := f.appState.GetJobData(jobID); saved {
		return nil
	}
	if _, err := os.Lstat(filepath.Join(f.root, jobID)); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	log.Info("📁 Job %s has a folder from before nairid restarted, removing it if all in it is safe to lose", jobID)
	if err := f.CleanupOrphanedJobFolders(); err != nil {
		return fmt.Errorf("failed to clear the old folder of job %s: %w", jobID, err)
	}
	if _, err := os.Lstat(filepath.Join(f.root, jobID)); !errors.Is(err, fs.ErrNotExist) {
		return ErrJobFolderKept
	}
	return nil
}

// JobReposExist says whether every repo folder of a job is still a worktree of its clone.
func JobReposExist(repos []models.JobRepo) bool {
	for _, repo := range repos {
		git := clients.NewGitClient()
		clonePath := repo.ClonePath
		git.SetRepoPathProvider(func() string { return clonePath })
		if !git.WorktreeExists(repo.WorktreePath) {
			return false
		}
	}
	return true
}
