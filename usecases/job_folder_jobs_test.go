//go:build !windows

package usecases

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"nairid/models"
)

func TestExtraRepoClones_StateSaysWhenEveryCloneIsThere(t *testing.T) {
	f := newExtraClonesFixture(t, "acme/web")
	clones := f.clones(t, "acme/web")
	if got := clones.State(); got != ClonesBeingMade {
		t.Errorf("before the first pass the state is %v, want being made", got)
	}

	clones.MakeMissing()
	if got := clones.State(); got != ClonesReady {
		t.Errorf("after the clone the state is %v, want ready:\n%s", got, f.logs.String())
	}

	clones.mu.Lock()
	if got := clones.State(); got != ClonesBeingMade {
		t.Errorf("while a pass runs the state is %v, want being made", got)
	}
	clones.mu.Unlock()
}

func TestExtraRepoClones_StateIsNotMadeForAFolderItCannotUseOrAfterThreeFailures(t *testing.T) {
	f := newExtraClonesFixture(t, "acme/web")
	writeFileIn(t, filepath.Join(f.ownerDir, "web", "work.txt"), "work")
	clones := f.clones(t, "acme/web")
	clones.MakeMissing()
	if got := clones.State(); got != ClonesNotMade {
		t.Errorf("with a folder that is not the clone the state is %v, want not made", got)
	}

	failing := f.clones(t, "acme/cli")
	failing.MakeMissing()
	if got := failing.State(); got != ClonesBeingMade {
		t.Errorf("after one failed clone the state is %v, want being made", got)
	}
	failing.MakeMissing()
	failing.MakeMissing()
	if got := failing.State(); got != ClonesNotMade {
		t.Errorf("after three failed clones the state is %v, want not made", got)
	}
}

func TestAgentJobFolders_MakesNothingUntilEveryCloneIsThere(t *testing.T) {
	f := newJobFoldersFixture(t)
	state := ClonesBeingMade
	agentFolders := f.useCase.NewAgentJobFolders([]AgentRepo{
		{Name: mustParseRepoName(t, "github.com/acme/api"), ClonePath: f.api},
		{Name: mustParseRepoName(t, "github.com/acme/web"), ClonePath: f.web},
	}, func() ClonesState { return state })

	for want, got := range map[error]ClonesState{ErrReposBeingCloned: ClonesBeingMade, ErrReposNotCloned: ClonesNotMade} {
		state = got
		if _, _, _, err := agentFolders.MakeJobFolder("job_1"); !errors.Is(err, want) {
			t.Errorf("MakeJobFolder gave %v, want %v", err, want)
		}
		if pathExists(filepath.Join(f.home, ".eksec_jobs")) || branchExistsIn(f.web, "nairid/job_1") {
			t.Error("a folder was made before every clone was there")
		}
		if err := agentFolders.CleanupOrphanedJobFolders(); err != nil {
			t.Errorf("the clean-up before the clones are there: %v", err)
		}
	}

	state = ClonesReady
	folder, repos, done, err := agentFolders.MakeJobFolder("job_1")
	if err != nil {
		t.Fatal(err)
	}
	done()
	if folder != filepath.Join(f.root(), "job_1") || len(repos) != 2 || !strings.HasPrefix(repos[0].BranchName, "nairid/") {
		t.Errorf("made %s with %+v, want the folder of job_1 with both repos on a new branch", folder, repos)
	}
	if !agentFolders.HasRepos(repos) || agentFolders.HasRepos(append(repos, models.JobRepo{Repo: "acme/cli"})) {
		t.Error("HasRepos does not say which repos the agent has")
	}
	if !JobReposExist(repos) {
		t.Error("JobReposExist says the new folder is not there")
	}
	if err := os.RemoveAll(repos[1].WorktreePath); err != nil {
		t.Fatal(err)
	}
	f.git(f.web, "worktree", "prune")
	if JobReposExist(repos) {
		t.Error("JobReposExist says a removed repo folder is there")
	}
}

func TestMakeJobFolder_WritesRulesFilesThatOnlyPointAtEachReposOwn(t *testing.T) {
	f := newJobFoldersFixture(t)
	writeFileIn(t, filepath.Join(f.api, "CLAUDE.md"), "api rules")
	f.git(f.api, "add", "CLAUDE.md")
	f.git(f.api, "commit", "-q", "-m", "rules")
	f.git(f.api, "push", "-q", "origin", "main")

	folder, _, done := f.makeJobFolder(t, f.jobFolders(t), "job_1")
	done()

	want := map[string]string{
		"CLAUDE.md": "# Rules for this job folder\n\nThis folder holds two repositories. Each has its own rules file. " +
			"Follow both:\n\n@acme/api/CLAUDE.md\n@acme/web/CLAUDE.md\n",
		"AGENTS.md": "# Rules for this job folder\n\nThis folder holds two repositories. Each has its own rules file. " +
			"Read both and follow them:\n\n- acme/api/AGENTS.md\n- acme/web/AGENTS.md\n",
	}
	for name, content := range want {
		if got := readFile(t, filepath.Join(folder, name)); got != content {
			t.Errorf("%s is\n%q\nwant\n%q", name, got, content)
		}
	}
	if got := readFile(t, filepath.Join(folder, "acme", "api", "CLAUDE.md")); got != "api rules" {
		t.Errorf("the repo's own rules file is %q", got)
	}
}

// A git hook of a repo runs while its worktree is added, and can put a link where a rules file goes. The link
// stays, and nothing is written through it.
func TestMakeJobFolder_WritesNoRulesFileThroughALinkAHookPutThere(t *testing.T) {
	f := newJobFoldersFixture(t)
	outside := filepath.Join(t.TempDir(), "outside.md")
	writeFileIn(t, outside, "not the job's")
	hook := "#!/bin/sh\nln -s '" + outside + "' ../../CLAUDE.md\n"
	if err := os.WriteFile(filepath.Join(f.web, ".git", "hooks", "post-checkout"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}

	folder, _, done := f.makeJobFolder(t, f.jobFolders(t), "job_1")
	done()

	if got := readFile(t, outside); got != "not the job's" {
		t.Errorf("the file the link points at was written: %q", got)
	}
	if target, err := os.Readlink(filepath.Join(folder, "CLAUDE.md")); err != nil || target != outside {
		t.Errorf("the hook's link is %q (%v), want it left as it is", target, err)
	}
	if !strings.Contains(readFile(t, filepath.Join(folder, "AGENTS.md")), "acme/web/AGENTS.md") {
		t.Error("the other rules file was not written")
	}
}

// A rules file is safe to lose only while it is a plain file that holds what nairid wrote: the agent's own text
// in it, or anything else by that name, keeps the folder.
func TestCleanupOrphanedJobFolders_KeepsARulesFileNairidDidNotWrite(t *testing.T) {
	replace := func(t *testing.T, path string, put func(path string) error) {
		t.Helper()
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := put(path); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		why    string
		change func(t *testing.T, folder string) (kept string)
	}{
		{"the agent's notes in CLAUDE.md", func(t *testing.T, folder string) string {
			writeFileIn(t, filepath.Join(folder, "CLAUDE.md"), "# My notes\nthe agent's own findings\n")
			return filepath.Join(folder, "CLAUDE.md")
		}},
		{"a line added to AGENTS.md", func(t *testing.T, folder string) string {
			path := filepath.Join(folder, "AGENTS.md")
			writeFileIn(t, path, readFile(t, path)+"- my own rule\n")
			return path
		}},
		{"other bytes of the same size in CLAUDE.md", func(t *testing.T, folder string) string {
			path := filepath.Join(folder, "CLAUDE.md")
			writeFileIn(t, path, strings.Replace(readFile(t, path), "Follow both", "Follow none", 1))
			return path
		}},
		{"an empty AGENTS.md", func(t *testing.T, folder string) string {
			writeFileIn(t, filepath.Join(folder, "AGENTS.md"), "")
			return filepath.Join(folder, "AGENTS.md")
		}},
		{"a folder named AGENTS.md with the agent's file in it", func(t *testing.T, folder string) string {
			path := filepath.Join(folder, "AGENTS.md")
			replace(t, path, func(path string) error { return os.Mkdir(path, 0o755) })
			writeFileIn(t, filepath.Join(path, "draft.md"), "draft")
			return filepath.Join(path, "draft.md")
		}},
		{"an empty folder named CLAUDE.md", func(t *testing.T, folder string) string {
			path := filepath.Join(folder, "CLAUDE.md")
			replace(t, path, func(path string) error { return os.Mkdir(path, 0o755) })
			return path
		}},
		{"a FIFO named CLAUDE.md", func(t *testing.T, folder string) string {
			path := filepath.Join(folder, "CLAUDE.md")
			replace(t, path, func(path string) error { return syscall.Mkfifo(path, 0o644) })
			return path
		}},
	} {
		t.Run(tc.why, func(t *testing.T) {
			f := newJobFoldersFixture(t)
			folders := f.jobFolders(t)
			folder, repos, done := f.makeJobFolder(t, folders, "job_1")
			f.pushJobBranches(t, repos)
			done()
			kept := tc.change(t, folder)

			finished := make(chan error, 1)
			go func() { finished <- folders.CleanupOrphanedJobFolders() }()
			select {
			case err := <-finished:
				if err != nil {
					t.Fatalf("CleanupOrphanedJobFolders: %v", err)
				}
			case <-time.After(time.Minute):
				t.Fatal("the clean-up still waits after a minute")
			}

			if !pathExists(kept) {
				t.Errorf("the clean-up removed %s", kept)
			}
		})
	}
}

// The reviewer's s25: a folder made by an earlier version of nairid holds the rules text that version wrote. After
// an update the clean-up still removes it once all its work is on GitHub, and a text nairid never wrote keeps it.
func TestCleanupOrphanedJobFolders_RemovesAFolderWithAnEarlierRulesText(t *testing.T) {
	earlierText := func(repos []models.JobRepo) map[string]string {
		texts := rulesFiles(repos)
		texts[claudeRulesFile] = strings.Replace(texts[claudeRulesFile], "Follow both:", "Follow both of them:", 1)
		return texts
	}
	original := rulesFileTexts
	rulesFileTexts = append(slices.Clone(original), earlierText)
	t.Cleanup(func() { rulesFileTexts = original })

	for _, tc := range []struct {
		why      string
		text     string
		wantKept bool
	}{
		{"the text an earlier version wrote", "Follow both of them:", false},
		{"a text no version wrote", "Follow both of these:", true},
	} {
		t.Run(tc.why, func(t *testing.T) {
			f := newJobFoldersFixture(t)
			folders := f.jobFolders(t)
			folder, repos, done := f.makeJobFolder(t, folders, "job_1")
			f.pushJobBranches(t, repos)
			done()
			path := filepath.Join(folder, claudeRulesFile)
			writeFileIn(t, path, strings.Replace(readFile(t, path), "Follow both:", tc.text, 1))

			if err := folders.CleanupOrphanedJobFolders(); err != nil {
				t.Fatalf("CleanupOrphanedJobFolders: %v", err)
			}

			if kept := pathExists(folder); kept != tc.wantKept {
				t.Errorf("the job folder kept: %v, want %v", kept, tc.wantKept)
			}
		})
	}
}

// On a hosted agent the rules files are written as the agent user, who owns the job folder, never as nairid's.
func TestMakeJobFolder_WritesTheRulesFilesAsTheAgentUser(t *testing.T) {
	g := hostedJobFolders(t, fiveRepos[:2])

	folder, _, done, err := g.folders.MakeJobFolder("job_1")
	if err != nil {
		t.Fatal(err)
	}
	done()

	for _, name := range JobFolderFiles {
		path := filepath.Join(folder, name)
		if !strings.Contains(g.fake.SudoCalls(), "-u agentrunner sh -c ") || !strings.Contains(g.fake.SudoCalls(), " sh "+path+" 644\n") {
			t.Errorf("%s was not written as the agent user; sudo ran:\n%s", path, g.fake.SudoCalls())
		}
		if content := readFile(t, path); !strings.HasPrefix(content, "# Rules for this job folder") {
			t.Errorf("%s holds %q", path, content)
		}
	}
}

// A repo folder that holds a git repository of its own, at any depth, keeps its job folder, also when git status
// of the repo folder shows nothing, as after the repo's save committed it as a gitlink and pushed: the inner
// repository's own commits are not on GitHub.
func TestCleanupOrphanedJobFolders_KeepsARepoFolderWithARepositoryOfItsOwn(t *testing.T) {
	commitAndPush := func(f *jobFoldersFixture, dir string) {
		f.git(dir, "add", "-A")
		f.git(dir, "commit", "-q", "-m", "saved")
		f.git(dir, "push", "-q", "origin", "HEAD")
	}
	for _, tc := range []struct {
		why  string
		make func(t *testing.T, f *jobFoldersFixture, web string) (kept string)
	}{
		{"a repository made in it, with a commit, saved as a gitlink", func(t *testing.T, f *jobFoldersFixture, web string) string {
			nested := filepath.Join(web, "nested")
			f.git(web, "init", "-q", "nested")
			writeFileIn(t, filepath.Join(nested, "n.txt"), "only in the nested commit")
			f.git(nested, "add", "-A")
			f.git(nested, "commit", "-q", "-m", "nested")
			commitAndPush(f, web)
			return filepath.Join(nested, "n.txt")
		}},
		{"a worktree added deep inside it, saved as a gitlink", func(t *testing.T, f *jobFoldersFixture, web string) string {
			f.git(web, "worktree", "add", "-q", "-b", "agent-wt", filepath.Join("deep", "wt"))
			commitAndPush(f, web)
			return filepath.Join(web, "deep", "wt", ".git")
		}},
		{"a .git file in an ignored folder", func(t *testing.T, f *jobFoldersFixture, web string) string {
			writeFileIn(t, filepath.Join(web, ".gitignore"), "ignored/\n")
			commitAndPush(f, web)
			writeFileIn(t, filepath.Join(web, "ignored", "x", ".git"), "gitdir: elsewhere\n")
			return filepath.Join(web, "ignored", "x", ".git")
		}},
	} {
		t.Run(tc.why, func(t *testing.T) {
			f := newJobFoldersFixture(t)
			folders := f.jobFolders(t)
			folder, repos, done := f.makeJobFolder(t, folders, "job_1")
			f.pushJobBranches(t, repos)
			done()
			kept := tc.make(t, f, filepath.Join(folder, "acme", "web"))

			if err := folders.CleanupOrphanedJobFolders(); err != nil {
				t.Fatalf("CleanupOrphanedJobFolders: %v", err)
			}
			if !pathExists(kept) {
				t.Errorf("the clean-up removed %s", kept)
			}
		})
	}

	f := newJobFoldersFixture(t)
	folders := f.jobFolders(t)
	folder, repos, done := f.makeJobFolder(t, folders, "job_1")
	f.pushJobBranches(t, repos)
	done()
	if err := folders.CleanupOrphanedJobFolders(); err != nil || pathExists(folder) {
		t.Errorf("a job folder with all its work on GitHub and no repository inside a repo folder stays (%v)", err)
	}
}
