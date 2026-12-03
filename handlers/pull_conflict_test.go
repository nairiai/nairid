package handlers

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"nairid/models"
)

// pullConflictJob is a job whose last turn was cut short with a file in its folder while a person
// pushed a commit to the job's branch on GitHub, for example with "Update branch" on its PR.
type pullConflictJob struct {
	r      *safetyNetRepo
	branch string
	dir    string
	main   string
	mu     sync.Mutex
	seen   []string
	// seenCommitted is f.txt as the agent found it, which its first turn committed.
	seenCommitted []string
	// branches is, at each turn, the job's stored branch and the folder's branch.
	branches [][2]string
}

func newPullConflictJob(t *testing.T, maxConcurrency, file string, conflict bool) *pullConflictJob {
	t.Helper()
	agent := &turnScriptAgent{}
	j := &pullConflictJob{r: newSafetyNetRepo(t, maxConcurrency, agent)}
	saw := func(dir string) {
		content, _ := os.ReadFile(filepath.Join(dir, file))
		committed, _ := os.ReadFile(filepath.Join(dir, "f.txt"))
		folderBranch, _ := exec.Command("git", "-C", dir, "branch", "--show-current").Output()
		stored, _ := j.r.handler.appState.GetJobData("j1")
		j.mu.Lock()
		j.branches = append(j.branches, [2]string{stored.BranchName, strings.TrimSpace(string(folderBranch))})
		j.seen = append(j.seen, string(content))
		j.seenCommitted = append(j.seenCommitted, string(committed))
		j.mu.Unlock()
	}
	agent.turns = []func(string){func(dir string) { writeText(t, dir, "f.txt", "base\n") }, saw, saw, saw}
	j.r.start("j1", "cmsg_1", models.AgentModeExecute)
	job := j.r.job("j1")
	j.branch, j.dir = job.BranchName, cmp.Or(job.WorktreePath, j.r.repo)
	j.main = j.r.git(j.r.remote, "rev-parse", "refs/heads/main")

	other := t.TempDir()
	j.r.git(other, "clone", "-q", "--branch", j.branch, j.r.remote, ".")
	remoteFile := file
	if !conflict {
		remoteFile = "remote.txt"
	}
	writeText(t, other, remoteFile, "remote\n")
	j.r.git(other, "add", remoteFile)
	j.r.git(other, "commit", "-q", "-m", "a person's commit")
	j.r.git(other, "push", "-q", "origin", j.branch)

	if _, err := j.r.handler.appState.ChangeJob("j1", func(stored *models.JobData) {
		stored.UnsavedWork, stored.Status = true, models.JobStatusInProgress
	}); err != nil {
		t.Fatal(err)
	}
	writeText(t, j.dir, file, "interrupted\n")
	return j
}

func (j *pullConflictJob) inRebase() bool {
	path := j.r.git(j.dir, "rev-parse", "--git-path", "rebase-merge")
	if !filepath.IsAbs(path) {
		path = filepath.Join(j.dir, path)
	}
	_, err := os.Stat(path)
	return err == nil
}

// followUp sends the job's next message and checks what must hold after every turn.
func (j *pullConflictJob) followUp(t *testing.T, turn int) []string {
	t.Helper()
	processedMessageID := "cmsg_" + string(rune('0'+turn))
	err := j.r.handler.handleUserMessage(context.Background(), followUpTo("j1", processedMessageID))
	notices := j.r.noticesOf(processedMessageID)
	if err != nil {
		t.Fatalf("turn %d failed, the thread gets %q", turn, errorMessageText(err))
	}
	for _, notice := range notices {
		if strings.Contains(notice, "nairid encountered error") || strings.Contains(notice, "CONFLICT") || strings.Contains(notice, "hint:") {
			t.Errorf("turn %d: the thread got git's own text: %q", turn, notice)
		}
	}
	j.mu.Lock()
	ran := len(j.seen)
	j.mu.Unlock()
	if ran != turn-1 {
		t.Errorf("turn %d: the agent ran %d follow-up turns, want %d", turn, ran, turn-1)
	}
	if j.inRebase() {
		t.Errorf("turn %d: the folder is left in the middle of a rebase", turn)
	}
	if stash := j.r.git(j.r.repo, "stash", "list"); stash != "" {
		t.Errorf("turn %d: work went to the stash list that every job folder shares: %q", turn, stash)
	}
	if got := j.r.git(j.r.remote, "rev-parse", "refs/heads/main"); got != j.main {
		t.Errorf("turn %d: the default branch moved", turn)
	}
	return notices
}

func (j *pullConflictJob) onGitHub(branch, file string) string {
	out, _ := exec.Command("git", "-C", j.r.remote, "show", "refs/heads/"+branch+":"+file).Output()
	return string(out)
}

// The job keeps its own commits on a new branch, which is on GitHub after the first turn, and the thread
// is told once where it is. The person's commit stays on the job's old branch. No turn fails.
// At every turn the agent finds the files as it last wrote them, so it needs no word that its edits moved.
func TestAConflictWithNewCommitsOnTheJobsBranchNeverStopsTheJob(t *testing.T) {
	for _, setup := range safetyNetSetups {
		for _, kind := range []struct{ name, file string }{
			{"a tracked file", "f.txt"},
			{"an untracked file", "new.txt"},
		} {
			t.Run(setup.name+", "+kind.name, func(t *testing.T) {
				j := newPullConflictJob(t, setup.maxConcurrency, kind.file, true)

				notices := j.followUp(t, 2)
				moved := j.r.job("j1").BranchName
				if moved == j.branch || !strings.HasPrefix(moved, "nairid/") {
					t.Fatalf("the job is on %q, want a new nairid/ branch (it was on %s)", moved, j.branch)
				}
				if want := "Work saved on branch " + moved + ". No PR is open."; len(notices) != 1 || notices[0] != want {
					t.Errorf("turn 2 notices %q, want %q", notices, want)
				}
				if got := j.onGitHub(moved, kind.file); got != "interrupted\n" {
					t.Errorf("%s on GitHub's %s = %q, want the job's work", kind.file, moved, got)
				}
				if got := j.onGitHub(j.branch, kind.file); got != "remote\n" {
					t.Errorf("%s on GitHub's %s = %q, want the person's commit kept", kind.file, j.branch, got)
				}

				for _, turn := range []int{3, 4} {
					if notices := j.followUp(t, turn); len(notices) != 0 {
						t.Errorf("turn %d notices %q, want none", turn, notices)
					}
					if stored := j.r.job("j1").BranchName; stored != moved {
						t.Errorf("turn %d: the job is on %q, want %q", turn, stored, moved)
					}
				}
				j.mu.Lock()
				defer j.mu.Unlock()
				for i, content := range j.seen {
					if content != "interrupted\n" {
						t.Errorf("turn %d: the agent found %q in %s, want what it last wrote there", i+2, content, kind.file)
					}
				}
				for i, branches := range j.branches {
					if branches[0] != branches[1] {
						t.Errorf("turn %d: during the turn the job's stored branch is %q, the folder is on %q", i+2, branches[0], branches[1])
					}
				}
				if kind.file != "f.txt" {
					for i, content := range j.seenCommitted {
						if content != "base\n" {
							t.Errorf("turn %d: the agent found %q in f.txt, want what its first turn committed", i+2, content)
						}
					}
				}
			})
		}
	}
}

// Without a conflict the cut-short edit goes to GitHub on the job's own branch, on top of the person's
// commit, and the job stays on that branch.
func TestACutShortEditWithoutAConflictStaysOnTheJobsBranch(t *testing.T) {
	for _, setup := range safetyNetSetups {
		t.Run(setup.name, func(t *testing.T) {
			j := newPullConflictJob(t, setup.maxConcurrency, "f.txt", false)

			j.followUp(t, 2)
			if stored := j.r.job("j1").BranchName; stored != j.branch {
				t.Errorf("the job moved to %q, want it on %s", stored, j.branch)
			}
			if got := j.onGitHub(j.branch, "f.txt"); got != "interrupted\n" {
				t.Errorf("f.txt on GitHub = %q, want the cut-short edit", got)
			}
			if got := j.onGitHub(j.branch, "remote.txt"); got != "remote\n" {
				t.Errorf("remote.txt on GitHub = %q, want the person's commit", got)
			}
		})
	}
}
