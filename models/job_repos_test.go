package models

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// jobFolderJob is a job of backend-bot, an agent with the repos acme/api and acme/web, laid out in a job folder.
func jobFolderJob(jobFolder string) JobData {
	return JobData{
		JobID: "j1", BranchName: "nairid/fix-login", WorktreePath: jobFolder, ClaudeSessionID: "ses_1",
		ProcessedMessageID: "cmsg_1", Status: JobStatusCompleted, Mode: AgentModeExecute,
		StartedAt:    time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC),
		PullRequests: []JobPullRequest{},
		Repos: []JobRepo{
			{
				Repo: "acme/api", ClonePath: "/home/agentrunner/repos/acme/api",
				WorktreePath: filepath.Join(jobFolder, "acme", "api"), BranchName: "nairid/fix-login",
				PullRequests: []JobPullRequest{{Number: 41, URL: "https://github.com/acme/api/pull/41"}},
			},
			{
				Repo: "acme/web", ClonePath: "/home/agentrunner/repos/acme/web",
				WorktreePath: filepath.Join(jobFolder, "acme", "web"), BranchName: "nairid/fix-login",
			},
		},
	}
}

func savedJobKeys(t *testing.T, statePath, jobID string) map[string]json.RawMessage {
	t.Helper()
	written, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var keys struct {
		Jobs map[string]map[string]json.RawMessage `json:"jobs"`
	}
	if err := json.Unmarshal(written, &keys); err != nil {
		t.Fatal(err)
	}
	return keys.Jobs[jobID]
}

func TestAJobFolderJobIsReadBackWithItsRepos(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	saved := jobFolderJob(filepath.Join(t.TempDir(), "j1"))
	if err := NewAppState("agent", statePath).UpdateJobData("j1", saved); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}

	if got := loaded.Jobs["j1"].Repos; !reflect.DeepEqual(got, saved.Repos) {
		t.Errorf("Repos = %+v, want %+v", got, saved.Repos)
	}
}

// A job with one repo, or none, is saved without the key, as the Part 1 builds save it.
func TestAJobWithoutReposIsSavedWithoutTheKey(t *testing.T) {
	writes := map[string]func(state *AppState, job JobData) error{
		"UpdateJobData": func(state *AppState, job JobData) error { return state.UpdateJobData(job.JobID, job) },
		"CompleteTurn":  func(state *AppState, job JobData) error { return state.CompleteTurn(job, nil, time.Now()) },
		"Restore": func(state *AppState, job JobData) error {
			return state.Restore(map[string]*JobData{job.JobID: &job}, nil, nil, nil)
		},
	}
	jobs := map[string]JobData{
		"one repo, one job at a time": {JobID: "j1", BranchName: "nairid/fix-login", ProcessedMessageID: "cmsg_1"},
		"one repo, several jobs": {
			JobID: "j1", BranchName: "nairid/fix-login", WorktreePath: "/tmp/wt/j1", ProcessedMessageID: "cmsg_1",
		},
		"no repo": {JobID: "j1", ProcessedMessageID: "cmsg_1"},
		"an empty list from the caller": {
			JobID: "j1", BranchName: "nairid/fix-login", ProcessedMessageID: "cmsg_1", Repos: []JobRepo{},
		},
	}
	for writeName, write := range writes {
		for jobName, job := range jobs {
			t.Run(writeName+", "+jobName, func(t *testing.T) {
				statePath := filepath.Join(t.TempDir(), "state.json")
				if err := write(NewAppState("agent", statePath), job); err != nil {
					t.Fatal(err)
				}
				if saved, has := savedJobKeys(t, statePath, "j1")["repos"]; has {
					t.Errorf("the job is saved with repos %s, want no such key", saved)
				}
			})
		}
	}
}

func TestAJobOfTheOlderVersionLoadsWithoutRepos(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	writeOldState(t, statePath, oldJobData{
		JobID: "j1", BranchName: "nairid/fix-login", WorktreePath: "/tmp/wt/j1", ClaudeSessionID: "ses_1",
		PullRequestID: "41", Status: JobStatusCompleted, Mode: AgentModeExecute,
		UpdatedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
	})

	loaded, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	job := loaded.Jobs["j1"]
	if job.Repos != nil || job.BranchName != "nairid/fix-login" || job.WorktreePath != "/tmp/wt/j1" {
		t.Errorf("the older version's job loads as repos %+v, branch %q, folder %q",
			job.Repos, job.BranchName, job.WorktreePath)
	}
	if err := NewAppState("agent", statePath).Restore(loaded.Jobs, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if saved, has := savedJobKeys(t, statePath, "j1")["repos"]; has {
		t.Errorf("the job is written back with repos %s, want no such key", saved)
	}
}

// After going back, 0.0.142 must find the branch name and the job folder: with no branch it crashes at the
// job's next turn, and with one repo's folder it would go on there. With the job folder, which is no git
// worktree, its next turn ends with an error, and its recovery drops a job that was running.
func TestAJobFolderJobLoadsInTheOlderVersionWithItsBranchAndItsJobFolder(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	jobFolder := filepath.Join(t.TempDir(), "j1")
	if err := NewAppState("agent", statePath).UpdateJobData("j1", jobFolderJob(jobFolder)); err != nil {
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
	oldJob := old.Jobs["j1"]
	if oldJob == nil || oldJob.BranchName != "nairid/fix-login" || oldJob.WorktreePath != jobFolder ||
		oldJob.ClaudeSessionID != "ses_1" {
		t.Fatalf("0.0.142 read the job as %+v, want branch nairid/fix-login and folder %s", oldJob, jobFolder)
	}

	// 0.0.142 writes back only the keys it knows; this version then reads a job without repos.
	writeOldState(t, statePath, *oldJob)
	loaded, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState after the older version wrote the file: %v", err)
	}
	if job := loaded.Jobs["j1"]; job.Repos != nil || job.WorktreePath != jobFolder {
		t.Errorf("after the older version wrote the file the job has repos %+v and folder %q",
			job.Repos, job.WorktreePath)
	}
}

func TestAJobFolderJobIsSavedOnlyWithItsBranchAndItsJobFolder(t *testing.T) {
	writes := map[string]func(state *AppState, job JobData) error{
		"UpdateJobData": func(state *AppState, job JobData) error { return state.UpdateJobData(job.JobID, job) },
		"CompleteTurn":  func(state *AppState, job JobData) error { return state.CompleteTurn(job, nil, time.Now()) },
	}
	jobFolder := filepath.Join(t.TempDir(), "j1")
	broken := map[string]func(job *JobData){
		"no branch name":                     func(job *JobData) { job.BranchName = "" },
		"no folder":                          func(job *JobData) { job.WorktreePath = "" },
		"the folder of one of its repos":     func(job *JobData) { job.WorktreePath = job.Repos[0].WorktreePath },
		"a folder that does not hold a repo": func(job *JobData) { job.Repos[1].WorktreePath = filepath.Join(jobFolder+"-other", "acme", "web") },
		"a repo with no folder":              func(job *JobData) { job.Repos[1].WorktreePath = "" },
		"one repo, whose folder is the job's own": func(job *JobData) {
			job.Repos = job.Repos[:1]
			job.WorktreePath = job.Repos[0].WorktreePath
		},
		"no folder, with its repos at relative paths": func(job *JobData) {
			job.WorktreePath = ""
			for i := range job.Repos {
				job.Repos[i].WorktreePath = filepath.FromSlash(job.Repos[i].Repo)
			}
		},
	}
	for writeName, write := range writes {
		for brokenName, breakJob := range broken {
			t.Run(writeName+", "+brokenName, func(t *testing.T) {
				statePath := filepath.Join(t.TempDir(), "state.json")
				state := NewAppState("agent", statePath)
				earlier := jobFolderJob(jobFolder)
				if err := state.UpdateJobData("j1", earlier); err != nil {
					t.Fatal(err)
				}
				before, err := os.ReadFile(statePath)
				if err != nil {
					t.Fatal(err)
				}
				job := jobFolderJob(jobFolder)
				job.ProcessedMessageID = "cmsg_2"
				breakJob(&job)

				if err := write(state, job); err == nil {
					t.Fatal("the job was saved")
				}

				if stored, _ := state.GetJobData("j1"); !reflect.DeepEqual(*stored, earlier) {
					t.Errorf("the stored job is now %+v, want it unchanged", stored)
				}
				if state.IsMessageDone("cmsg_2") {
					t.Error("the message was marked done")
				}
				if after, _ := os.ReadFile(statePath); string(after) != string(before) {
					t.Error("the state file was written")
				}
			})
		}
	}
}

func TestStoredReposCannotBeChangedThroughACopy(t *testing.T) {
	state := NewAppState("agent", filepath.Join(t.TempDir(), "state.json"))
	if err := state.UpdateJobData("j1", jobFolderJob(filepath.Join(t.TempDir(), "j1"))); err != nil {
		t.Fatal(err)
	}

	job, _ := state.GetJobData("j1")
	job.Repos[0].Repo = "acme/changed"
	job.Repos[0].PullRequests[0].Number = 99
	all := state.GetAllJobs()
	all["j1"].Repos[0].Repo = "acme/changed-too"
	all["j1"].Repos[0].PullRequests[0].Number = 98

	stored, _ := state.GetJobData("j1")
	if stored.Repos[0].Repo != "acme/api" || stored.Repos[0].PullRequests[0].Number != 41 {
		t.Errorf("the stored repo is now %+v, want acme/api with PR #41", stored.Repos[0])
	}
}

func TestAWriteKeepsNoLinkToTheCallersRepos(t *testing.T) {
	writes := map[string]func(state *AppState, job JobData) error{
		"UpdateJobData": func(state *AppState, job JobData) error { return state.UpdateJobData(job.JobID, job) },
		"CompleteTurn":  func(state *AppState, job JobData) error { return state.CompleteTurn(job, nil, time.Now()) },
		"Restore": func(state *AppState, job JobData) error {
			return state.Restore(map[string]*JobData{job.JobID: &job}, nil, nil, nil)
		},
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			state := NewAppState("agent", filepath.Join(t.TempDir(), "state.json"))
			job := jobFolderJob(filepath.Join(t.TempDir(), "j1"))
			if err := write(state, job); err != nil {
				t.Fatal(err)
			}

			job.Repos[1].Repo = "acme/changed"
			job.Repos[0].PullRequests[0].Number = 99

			stored, _ := state.GetJobData("j1")
			if stored.Repos[1].Repo != "acme/web" || stored.Repos[0].PullRequests[0].Number != 41 {
				t.Errorf("the stored repos are now %+v", stored.Repos)
			}
		})
	}
}
