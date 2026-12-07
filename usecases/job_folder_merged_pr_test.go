//go:build !windows

package usecases

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"nairid/internal/testsupport"
)

// fakeGitHubPRs puts a gh first on PATH that writes down each call as "<folder name> <args>", and answers a PR
// lookup in a repo folder named like web from prs-web.json in dir, or with no PR. Every call fails while the
// file gh-fails is in dir.
func fakeGitHubPRs(t *testing.T) (dir string) {
	t.Helper()
	dir = t.TempDir()
	script := "#!/bin/sh\nrepo=$(basename \"$(pwd)\")\necho \"$repo $*\" >> '" + filepath.Join(dir, "calls") + "'\n" +
		"if [ -f '" + filepath.Join(dir, "gh-fails") + "' ]; then echo 'HTTP 502: Bad Gateway' >&2; exit 1; fi\n" +
		"case \"$1 $2\" in \"pr list\") cat '" + dir + "'/prs-\"$repo\".json 2>/dev/null || echo '[]' ;; *) exit 1 ;; esac\n"
	testsupport.WriteScript(t, filepath.Join(dir, "gh"), script)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

// pullRequestOf is gh's answer for one PR of a branch, in state, whose last commit is head.
func pullRequestOf(state, head string) string {
	return fmt.Sprintf(`[{"number":41,"state":%q,"createdAt":"2026-12-07T10:00:00Z","headRefOid":%q,"isCrossRepository":false}]`,
		state, head)
}

// onGitHub is a clone of acme/web's remote standing in for what people do on GitHub.
type onGitHub struct {
	git   func(dir string, args ...string) string
	clone string
}

func gitHubSideOf(t *testing.T, f *jobFoldersFixture, clone string) onGitHub {
	t.Helper()
	side := onGitHub{git: f.git, clone: filepath.Join(t.TempDir(), "github")}
	f.git(f.home, "clone", "-q", f.git(clone, "remote", "get-url", "origin"), side.clone)
	return side
}

// squashMerge merges the branch into main as one new commit, as GitHub's "Squash and merge" does.
func (g onGitHub) squashMerge(branch string) {
	g.git(g.clone, "fetch", "-q", "origin", branch)
	g.git(g.clone, "merge", "-q", "--squash", "FETCH_HEAD")
	g.git(g.clone, "commit", "-q", "-m", "Squashed PR #41")
	g.git(g.clone, "push", "-q", "origin", "main")
}

// mergeCommit merges the branch into main with a merge commit, as GitHub's "Create a merge commit" does.
func (g onGitHub) mergeCommit(branch string) {
	g.git(g.clone, "fetch", "-q", "origin", branch)
	g.git(g.clone, "merge", "-q", "--no-ff", "-m", "Merge PR #41", "FETCH_HEAD")
	g.git(g.clone, "push", "-q", "origin", "main")
}

// addCommitOn adds a commit to the branch on GitHub, as its "Update branch" button does, and gives its id.
func (g onGitHub) addCommitOn(branch string) string {
	g.git(g.clone, "fetch", "-q", "origin", branch)
	g.git(g.clone, "checkout", "-q", "-b", "update", "FETCH_HEAD")
	g.git(g.clone, "commit", "-q", "--allow-empty", "-m", "Merge main into the branch")
	g.git(g.clone, "push", "-q", "origin", "update:"+branch)
	g.git(g.clone, "checkout", "-q", "main")
	return g.git(g.clone, "rev-parse", "update")
}

func (g onGitHub) deleteBranch(branch string) {
	g.git(g.clone, "push", "-q", "origin", "--delete", branch)
}

// A job folder whose job ended is removed once all its work is on GitHub, also after its PR was merged and its
// branch deleted on GitHub, and a later job's fetch dropped the branch from the clones. Commits only a merged
// PR holds count as on GitHub: GitHub keeps the PR's last commit. Anything else is kept.
func TestCleanupOrphanedJobFolders_AfterTheBranchOfTheJobWasDeletedOnGitHub(t *testing.T) {
	for _, tc := range []struct {
		why string
		// onGitHub gives the PR's last commit when it is not the one the job pushed.
		onGitHub   func(g onGitHub, branch string) string
		gh         func(t *testing.T, ghDir, lastCommit string)
		afterwards func(t *testing.T, f *jobFoldersFixture, web string)
		removed    bool
		asked      bool
	}{
		{why: "squash-merged", onGitHub: squashMergedAndDeleted, gh: merged, removed: true, asked: true},
		{why: "merged with a merge commit", onGitHub: func(g onGitHub, branch string) string {
			g.mergeCommit(branch)
			g.deleteBranch(branch)
			return ""
		}, removed: true},
		{why: "squash-merged, with a commit made after the push", onGitHub: squashMergedAndDeleted, gh: merged,
			afterwards: func(t *testing.T, f *jobFoldersFixture, web string) {
				f.git(web, "commit", "-q", "--allow-empty", "-m", "not pushed")
			}, asked: true},
		{why: "squash-merged, with a file changed and not committed", onGitHub: squashMergedAndDeleted, gh: merged,
			afterwards: func(t *testing.T, f *jobFoldersFixture, web string) {
				writeFileIn(t, filepath.Join(web, "work.txt"), "changed, not committed")
			}},
		{why: "squash-merged, with a new file not committed", onGitHub: squashMergedAndDeleted, gh: merged,
			afterwards: func(t *testing.T, f *jobFoldersFixture, web string) {
				writeFileIn(t, filepath.Join(web, "new.txt"), "not committed")
			}},
		{why: "deleted with no PR", onGitHub: deleted, asked: true},
		{why: "deleted after its PR was closed, not merged", onGitHub: deleted,
			gh:    func(t *testing.T, ghDir, lastCommit string) { answerPRs(t, ghDir, pullRequestOf("CLOSED", lastCommit)) },
			asked: true},
		{why: "squash-merged, while GitHub cannot be asked", onGitHub: squashMergedAndDeleted,
			gh: func(t *testing.T, ghDir, lastCommit string) {
				merged(t, ghDir, lastCommit)
				writeFileIn(t, filepath.Join(ghDir, "gh-fails"), "")
			}, asked: true},
		{why: "squash-merged, with a last commit made on GitHub that the clone never got",
			onGitHub: func(g onGitHub, branch string) string {
				lastCommit := g.addCommitOn(branch)
				squashMergedAndDeleted(g, branch)
				return lastCommit
			}, gh: merged, asked: true},
		{why: "squash-merged, with a last commit gh gave that is not a commit id", onGitHub: squashMergedAndDeleted,
			gh: func(t *testing.T, ghDir, _ string) { merged(t, ghDir, "--all") }, asked: true},
	} {
		t.Run(tc.why, func(t *testing.T) {
			f := newJobFoldersFixture(t)
			ghDir := fakeGitHubPRs(t)
			folders := f.jobFolders(t)
			folder, repos, done := f.makeJobFolder(t, folders, "job_1")
			web := repos[1].WorktreePath
			writeFileIn(t, filepath.Join(web, "work.txt"), "first")
			f.git(web, "add", "work.txt")
			f.git(web, "commit", "-q", "-m", "first")
			writeFileIn(t, filepath.Join(web, "work.txt"), "second")
			f.git(web, "commit", "-q", "-am", "second")
			f.pushJobBranches(t, repos)
			done()
			lastCommit := f.git(web, "rev-parse", "HEAD")

			if onGitHub := tc.onGitHub(gitHubSideOf(t, f, repos[1].ClonePath), repos[1].BranchName); onGitHub != "" {
				lastCommit = onGitHub
			}
			if tc.gh != nil {
				tc.gh(t, ghDir, lastCommit)
			}
			laterFolder, laterRepos, laterDone := f.makeJobFolder(t, folders, "job_2")
			f.saveJob(t, "job_2", laterFolder, laterRepos)
			laterDone()
			if f.git(repos[1].ClonePath, "for-each-ref", "refs/remotes/origin/"+repos[1].BranchName) != "" {
				t.Fatal("the later job's fetch kept the branch deleted on GitHub")
			}
			if tc.afterwards != nil {
				tc.afterwards(t, f, web)
			}
			before := readFileIfThere(filepath.Join(web, "work.txt"))
			tip := f.git(repos[1].ClonePath, "rev-parse", repos[1].BranchName)

			if err := folders.CleanupOrphanedJobFolders(); err != nil {
				t.Fatalf("CleanupOrphanedJobFolders: %v", err)
			}

			if pathExists(folder) != !tc.removed {
				t.Fatalf("the folder of job_1 is there: %v, want %v", pathExists(folder), !tc.removed)
			}
			if !tc.removed && readFileIfThere(filepath.Join(web, "work.txt")) != before {
				t.Error("the clean-up changed a file in the kept folder")
			}
			if !branchExistsIn(repos[1].ClonePath, repos[1].BranchName) ||
				f.git(repos[1].ClonePath, "rev-parse", repos[1].BranchName) != tip {
				t.Errorf("the clone lost the branch %s or its last commit", repos[1].BranchName)
			}
			if !pathExists(laterFolder) {
				t.Error("the clean-up removed the folder of the later job")
			}
			calls := readFileIfThere(filepath.Join(ghDir, "calls"))
			if asked := strings.Contains(calls, "web pr list --head="+repos[1].BranchName+" "); asked != tc.asked {
				t.Errorf("GitHub was asked for the PRs of the branch: %v, want %v\n%s", asked, tc.asked, calls)
			}
			if strings.Contains(calls, "api ") {
				t.Errorf("GitHub was asked about the repo whose branch it still has:\n%s", calls)
			}
		})
	}
}

func squashMergedAndDeleted(g onGitHub, branch string) string {
	g.squashMerge(branch)
	g.deleteBranch(branch)
	return ""
}

func deleted(g onGitHub, branch string) string {
	g.deleteBranch(branch)
	return ""
}

func merged(t *testing.T, ghDir, lastCommit string) {
	answerPRs(t, ghDir, pullRequestOf("MERGED", lastCommit))
}

func answerPRs(t *testing.T, ghDir, answer string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(ghDir, "prs-web.json"), []byte(answer), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFileIfThere(path string) string {
	content, _ := os.ReadFile(path)
	return string(content)
}

// A commit that is not on GitHub while GitHub still has the job's branch is plainly not pushed: GitHub is not
// asked, at none of the clean-ups.
func TestCleanupOrphanedJobFolders_AsksGitHubNothingWhileItHasTheBranch(t *testing.T) {
	f := newJobFoldersFixture(t)
	ghDir := fakeGitHubPRs(t)
	folders := f.jobFolders(t)
	folder, repos, done := f.makeJobFolder(t, folders, "job_1")
	f.pushJobBranches(t, repos)
	done()
	f.git(repos[1].WorktreePath, "commit", "-q", "--allow-empty", "-m", "not pushed")

	for range 3 {
		if err := folders.CleanupOrphanedJobFolders(); err != nil {
			t.Fatalf("CleanupOrphanedJobFolders: %v", err)
		}
	}

	if !pathExists(folder) {
		t.Fatal("the clean-up removed a job folder with a commit that is not on GitHub")
	}
	if calls := readFileIfThere(filepath.Join(ghDir, "calls")); calls != "" {
		t.Errorf("GitHub was asked:\n%s", calls)
	}
}

// A kept folder is logged once per start, with what its files take and why it is kept, in fixed words only: a
// branch name is the agent's and could hold anything.
func TestCleanupOrphanedJobFolders_LogsAKeptFolderWithItsSize(t *testing.T) {
	f := newJobFoldersFixture(t)
	ghDir := fakeGitHubPRs(t)
	folders := f.jobFolders(t)
	_, repos, done := f.makeJobFolder(t, folders, "job_1")
	done()
	web := repos[1].WorktreePath
	f.git(web, "checkout", "-q", "-b", "nairid/agent-named-branch")
	writeFileIn(t, filepath.Join(web, "big.bin"), strings.Repeat("x", 3<<20))
	f.git(web, "add", "big.bin")
	f.git(web, "commit", "-q", "-m", "big")
	merged(t, ghDir, strings.Repeat("cd", 20))
	logs := testsupport.CaptureLog(t)

	for range 2 {
		if err := folders.CleanupOrphanedJobFolders(); err != nil {
			t.Fatalf("CleanupOrphanedJobFolders: %v", err)
		}
	}

	line := regexp.MustCompile(`Keeping the job folder job_1 that no job owns: (.*)\. It stays until someone removes it\. ` +
		`Its files take (\d+) MB`).FindStringSubmatch(logs.String())
	if line == nil || strings.Count(logs.String(), "Keeping the job folder job_1") != 1 {
		t.Fatalf("want one line for the kept folder with its size, got:\n%s", logs.String())
	}
	if megabytes, _ := strconv.Atoi(line[2]); megabytes < 3 || megabytes > 4 {
		t.Errorf("the kept folder takes %s MB, want 3 or 4", line[2])
	}
	if want := "the repo folder of acme/web " + commitsInNoMergedPR; line[1] != want {
		t.Errorf("kept because %q, want %q", line[1], want)
	}
	if strings.Contains(logs.String(), "agent-named-branch") {
		t.Errorf("the branch name is in the log:\n%s", logs.String())
	}
}
