package models

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// release144JobRepo and release144JobData are a job folder job as 0.0.144 reads and writes it: its repos have no
// work_saved_told.
type release144JobRepo struct {
	Repo             string           `json:"repo"`
	ClonePath        string           `json:"clone_path"`
	WorktreePath     string           `json:"worktree_path"`
	BranchName       string           `json:"branch_name"`
	PullRequests     []JobPullRequest `json:"pull_requests,omitempty"`
	WorkOnGitHub     bool             `json:"work_on_github,omitempty"`
	FilesPutAway     bool             `json:"files_put_away,omitempty"`
	CouldNotSaveTold string           `json:"could_not_save_told,omitempty"`
}

type release144JobData struct {
	oldJobData
	WorkSavedTold string              `json:"work_saved_told,omitempty"`
	Repos         []release144JobRepo `json:"repos,omitempty"`
}

// A repo's work_saved_told is one key more. 0.0.144 reads a file that has it, with every other key of the
// repo, and writes it back without it; this version then reads the repo as told for no branch, so the thread
// is told at most once more. A repo with nothing told is saved without the key.
func TestTheBranchARepoWasToldForIsAKeyRelease144Ignores(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	job := jobFolderJob(filepath.Join(t.TempDir(), "j1"))
	job.Repos[1].WorkSavedTold = "nairid/fix-login"
	job.Repos[1].CouldNotSaveTold = "push refused abc1234"
	if err := NewAppState("agent", statePath).UpdateJobData("j1", job); err != nil {
		t.Fatal(err)
	}
	if loaded, err := LoadState(statePath); err != nil || loaded.Jobs["j1"].Repos[1].WorkSavedTold != "nairid/fix-login" ||
		loaded.Jobs["j1"].Repos[0].WorkSavedTold != "" {
		t.Fatalf("read back as %+v, %v", loaded.Jobs["j1"].Repos, err)
	}

	written, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if got := bytes.Count(written, []byte(`"work_saved_told"`)); got != 1 {
		t.Errorf("the file holds work_saved_told %d times, want once, for acme/web only", got)
	}
	var release144 struct {
		AgentID string                        `json:"agent_id"`
		Jobs    map[string]*release144JobData `json:"jobs"`
	}
	if err := json.Unmarshal(written, &release144); err != nil {
		t.Fatalf("0.0.144 could not read the file: %v", err)
	}
	repo := release144.Jobs["j1"].Repos[1]
	if repo.Repo != "acme/web" || repo.BranchName != "nairid/fix-login" || repo.CouldNotSaveTold != "push refused abc1234" {
		t.Errorf("0.0.144 read acme/web as %+v", repo)
	}
	rewritten, err := json.Marshal(release144)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, rewritten, 0o644); err != nil {
		t.Fatal(err)
	}
	back, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("a file 0.0.144 wrote back cannot be read: %v", err)
	}
	if repo := back.Jobs["j1"].Repos[1]; repo.WorkSavedTold != "" || repo.CouldNotSaveTold != "push refused abc1234" {
		t.Errorf("a file 0.0.144 wrote back reads acme/web as %+v", repo)
	}

	if err := NewAppState("agent", statePath).UpdateJobData("j1", jobFolderJob(filepath.Join(t.TempDir(), "j1"))); err != nil {
		t.Fatal(err)
	}
	if written, _ := os.ReadFile(statePath); bytes.Contains(written, []byte(`"work_saved_told"`)) {
		t.Error("the state file holds work_saved_told though nothing was told")
	}
}
