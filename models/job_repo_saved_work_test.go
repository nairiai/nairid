package models

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// earlierJobRepo and earlierJobData are a job folder job as the builds before the safety net of every repo
// read and write it: they know the repos, not what the safety net saved for each.
type earlierJobRepo struct {
	Repo         string           `json:"repo"`
	ClonePath    string           `json:"clone_path"`
	WorktreePath string           `json:"worktree_path"`
	BranchName   string           `json:"branch_name"`
	PullRequests []JobPullRequest `json:"pull_requests,omitempty"`
}

type earlierJobData struct {
	oldJobData
	UnsavedWork bool             `json:"unsaved_work,omitempty"`
	Repos       []earlierJobRepo `json:"repos,omitempty"`
}

func savedWorkJob(t *testing.T) JobData {
	job := jobFolderJob(filepath.Join(t.TempDir(), "j1"))
	job.UnsavedWork = true
	job.OutsideFilesTold = true
	job.Repos[0].WorkOnGitHub = true
	job.Repos[1].FilesPutAway = true
	return job
}

func TestWhatTheSafetyNetSavedForEachRepoIsReadBack(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	saved := savedWorkJob(t)
	if err := NewAppState("agent", statePath).UpdateJobData("j1", saved); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	job := loaded.Jobs["j1"]
	if !job.OutsideFilesTold || !job.Repos[0].WorkOnGitHub || job.Repos[0].FilesPutAway ||
		job.Repos[1].WorkOnGitHub || !job.Repos[1].FilesPutAway {
		t.Errorf("the job is read back as told %v, repos %+v", job.OutsideFilesTold, job.Repos)
	}
	keys := savedJobKeys(t, statePath, "j1")
	if string(keys["outside_files_told"]) != "true" {
		t.Errorf("outside_files_told is saved as %s", keys["outside_files_told"])
	}
}

func TestAJobWithNothingToldIsSavedWithoutTheNewKeys(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	if err := NewAppState("agent", statePath).UpdateJobData("j1", jobFolderJob(filepath.Join(t.TempDir(), "j1"))); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"outside_files_told", "work_on_github", "files_put_away"} {
		if bytes.Contains(written, []byte(`"`+key+`"`)) {
			t.Errorf("the state file holds %q though nothing set it", key)
		}
	}
}

// An earlier build drops what it does not know at its next write. This version then reads every repo as maybe
// holding work that is not on GitHub, so work found there is the job's and is saved, never set aside, and the
// thread is told about files outside the repos at most once more.
func TestAJobWrittenBackByAnEarlierBuildLeavesItsWorkToTheJob(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	if err := NewAppState("agent", statePath).UpdateJobData("j1", savedWorkJob(t)); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var earlier struct {
		AgentID string                     `json:"agent_id"`
		Jobs    map[string]*earlierJobData `json:"jobs"`
	}
	if err := json.Unmarshal(written, &earlier); err != nil {
		t.Fatalf("an earlier build could not read the file: %v", err)
	}
	job := earlier.Jobs["j1"]
	if job == nil || len(job.Repos) != 2 || job.Repos[1].WorktreePath == "" || !job.UnsavedWork {
		t.Fatalf("an earlier build read the job as %+v", job)
	}
	rewritten, err := json.Marshal(earlier)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, rewritten, 0o644); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	back := loaded.Jobs["j1"]
	if back.OutsideFilesTold || !back.UnsavedWork {
		t.Errorf("after an earlier build wrote the file the job reads as told %v, unsaved %v", back.OutsideFilesTold, back.UnsavedWork)
	}
	for _, repo := range back.Repos {
		if repo.WorkOnGitHub || repo.FilesPutAway {
			t.Errorf("after an earlier build wrote the file %s reads as on GitHub %v, put away %v", repo.Repo, repo.WorkOnGitHub, repo.FilesPutAway)
		}
	}
}

// 0.0.142 and 0.0.143 know no repos: the new keys go with them.
func TestTheOlderVersionReadsAJobWithTheNewKeys(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	if err := NewAppState("agent", statePath).UpdateJobData("j1", savedWorkJob(t)); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var old oldPersistedState
	if err := json.Unmarshal(written, &old); err != nil {
		t.Fatalf("0.0.142 could not read the file: %v", err)
	}
	if job := old.Jobs["j1"]; job == nil || job.BranchName != "nairid/fix-login" {
		t.Errorf("0.0.142 read the job as %+v", job)
	}
}
