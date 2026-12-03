package usecases

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"nairid/models"
)

// jobFolderPair is a job folder j1, and the job folder j2 of another job of the same agent.
type jobFolderPair struct {
	f                 *jobFoldersFixture
	folder, other     string
	repos, otherRepos []models.JobRepo
}

func newJobFolderPair(t *testing.T) jobFolderPair {
	t.Helper()
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	folder, repos, done := f.makeJobFolder(t, folders, "j1")
	done()
	other, otherRepos, otherDone := f.makeJobFolder(t, folders, "j2")
	otherDone()
	return jobFolderPair{f, folder, other, repos, otherRepos}
}

func TestARepoFolderOfAJobPassesItsCheckOnlyAsNairidMadeIt(t *testing.T) {
	p := newJobFolderPair(t)
	for _, repo := range p.repos {
		if err := CheckJobRepoFolder(p.folder, repo); err != nil {
			t.Fatalf("%s as nairid made it fails its check: %v", repo.Repo, err)
		}
	}

	for name, change := range map[string]func(t *testing.T, p jobFolderPair) models.JobRepo{
		"a folder outside the job folder": func(_ *testing.T, p jobFolderPair) models.JobRepo {
			moved := p.repos[1]
			moved.WorktreePath = p.otherRepos[1].WorktreePath
			return moved
		},
		"the job folder itself": func(_ *testing.T, p jobFolderPair) models.JobRepo {
			moved := p.repos[1]
			moved.WorktreePath = p.folder
			return moved
		},
		"the other repo's clone": func(_ *testing.T, p jobFolderPair) models.JobRepo {
			swapped := p.repos[1]
			swapped.ClonePath = p.f.api
			return swapped
		},
		"a link to another job's folder": func(t *testing.T, p jobFolderPair) models.JobRepo {
			replaceWithLink(t, p.repos[1].WorktreePath, p.otherRepos[1].WorktreePath)
			return p.repos[1]
		},
		"an owner folder that is a link": func(t *testing.T, p jobFolderPair) models.JobRepo {
			replaceWithLink(t, filepath.Dir(p.repos[1].WorktreePath), filepath.Join(p.other, "acme"))
			return p.repos[1]
		},
		"a plain folder that is no worktree": func(t *testing.T, p jobFolderPair) models.JobRepo {
			if err := os.Rename(p.repos[1].WorktreePath, p.repos[1].WorktreePath+"-moved"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(p.repos[1].WorktreePath, 0o755); err != nil {
				t.Fatal(err)
			}
			return p.repos[1]
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newJobFolderPair(t)
			if err := CheckJobRepoFolder(p.folder, change(t, p)); err == nil {
				t.Error("the check passed")
			}
		})
	}
}

func replaceWithLink(t *testing.T, path, target string) {
	t.Helper()
	if err := os.Rename(path, path+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func TestFilesOutsideReposListsWhatIsNotInARepoFolderNorNairidsOwnFile(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	folder, repos, done := f.makeJobFolder(t, folders, "j1")
	done()

	outside, err := f.useCase.FilesOutsideRepos(folder, repos)
	if err != nil || len(outside) != 0 {
		t.Fatalf("a job folder as nairid made it lists %q (%v), want nothing", outside, err)
	}

	writeFileIn(t, filepath.Join(folder, "notes.md"), "n")
	writeFileIn(t, filepath.Join(folder, "acme", "extra.txt"), "x")
	writeFileIn(t, filepath.Join(folder, "other", "deep", "file.txt"), "x")
	writeFileIn(t, filepath.Join(folder, "acme", "web", "inside.txt"), "x")
	if err := os.Symlink(f.home, filepath.Join(folder, "home-link")); err != nil {
		t.Fatal(err)
	}
	writeFileIn(t, filepath.Join(folder, JobFolderFiles[0]), "changed by the agent")

	outside, err = f.useCase.FilesOutsideRepos(folder, repos)
	want := []string{JobFolderFiles[0], "acme/extra.txt", "home-link", "notes.md", "other"}
	if err != nil || !slices.Equal(outside, want) {
		t.Errorf("FilesOutsideRepos = %q (%v), want %q", outside, err, want)
	}

	if _, err := f.useCase.FilesOutsideRepos(filepath.Join(f.home, "elsewhere"), repos); err == nil {
		t.Error("a folder that is no job folder of the agent was listed")
	}
}

// A git repository inside a repo folder, at any depth, is outside the job's repos: a repository made there, a
// worktree added there, a .git file or a .git link. Neither the repo folder's own .git nor anything inside a
// repository found is listed.
func TestFilesOutsideReposNamesTheRepositoriesInsideARepoFolder(t *testing.T) {
	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	folder, repos, done := f.makeJobFolder(t, folders, "j1")
	done()
	web := filepath.Join(folder, "acme", "web")
	f.git(web, "init", "-q", "nested")
	f.git(filepath.Join(web, "nested"), "init", "-q", "inner")
	f.git(web, "worktree", "add", "-q", "-b", "agent-wt", filepath.Join("deep", "wt"))
	writeFileIn(t, filepath.Join(folder, "acme", "api", "lib", ".git"), "gitdir: elsewhere\n")
	if err := os.MkdirAll(filepath.Join(web, "linked"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.home, filepath.Join(web, "linked", ".git")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(web, "nested"), filepath.Join(web, "link-to-nested")); err != nil {
		t.Fatal(err)
	}

	outside, err := f.useCase.FilesOutsideRepos(folder, repos)
	want := []string{"acme/api/lib", "acme/web/deep/wt", "acme/web/linked", "acme/web/nested"}
	if err != nil || !slices.Equal(outside, want) {
		t.Errorf("FilesOutsideRepos = %q (%v), want %q", outside, err, want)
	}
}
