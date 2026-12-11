package models

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// jobDataOf0145 and jobRepoOf0145 are JobData and JobRepo as nairid 0.0.145 has them, copied letter for letter:
// the last version without merge requests, and the one a rollback goes back to.
type jobDataOf0145 struct {
	JobID              string    `json:"job_id"`
	BranchName         string    `json:"branch_name"`
	WorktreePath       string    `json:"worktree_path,omitempty"` // Path to the job's git worktree (empty if using main repo)
	ClaudeSessionID    string    `json:"claude_session_id"`
	PullRequestID      string    `json:"pull_request_id"`            // GitHub PR number (e.g., "123") - empty if no PR created yet
	LastMessage        string    `json:"last_message"`               // The last message sent to Claude for this job
	ProcessedMessageID string    `json:"processed_message_id"`       // ID of the chat platform message being processed
	MessageLink        string    `json:"message_link"`               // Link to the original chat message
	Status             JobStatus `json:"status"`                     // Current status of the job: "in_progress" or "completed"
	Mode               AgentMode `json:"mode"`                       // "execute" or "ask" - determines if agent can modify files
	SystemPrompt       string    `json:"system_prompt,omitempty"`    // The first message's instructions, to start the job over if a stop leaves it without a session
	ReasoningEffort    string    `json:"reasoning_effort,omitempty"` // CLI effort level the backend sent when the conversation started; empty = model default
	EffortModel        string    `json:"effort_model,omitempty"`     // --model id the level was checked against; it applies only while the agent runs that model
	// Latest per-agent cap on one CLI run the backend sent; 0 means NAIRI_MAX_SESSION_MS or 1h.
	SessionTimeoutMs int64 `json:"session_timeout_ms,omitempty"`
	// The first message as received, kept until the job has a session. The CLI only keeps the
	// instructions once a session exists, so a restart or a reply before then has to start over from this.
	StartPayload json.RawMessage `json:"start_payload,omitempty"`
	UpdatedAt    time.Time       `json:"updated_at"`
	StartedAt    time.Time       `json:"started_at,omitzero"`
	// pull_request_id stays as it was, for older versions that know only that key. This version always
	// writes the list, also when it is empty, so a missing key means an older version wrote the job.
	PullRequests []JobPullRequest `json:"pull_requests"`
	// Whether the coding tool's session began in the job's folder. False for a job of an agent with no
	// repository, and for a job an older version began: its tool began in WorktreePath, or where nairid was started.
	SessionInJobFolder bool `json:"session_in_job_folder,omitempty"`
	// Whether the job's Claude Code session began with Nairi's rules in its system prompt. Claude Code keeps
	// the system prompt of a session's first turn, so a session begun without them gets them in front of each message.
	SessionHasRules bool `json:"session_has_rules,omitempty"`
	// Whether the job's last turn ended with work that is not on GitHub yet. Work found in a folder before
	// a turn is this job's to save only then. An older version pushed at the end of every turn.
	UnsavedWork bool `json:"unsaved_work,omitempty"`
	// When the job's last turn began or ended. In the repository that all jobs share, the job with the
	// latest one owns the work found there while its UnsavedWork is true, also after a restart.
	LastTurnAt time.Time `json:"last_turn_at,omitzero"`
	// Whether the job's last save that failed left none of its files in its folder: they were committed,
	// or set aside under its id. Files found in its folder later are then not its own.
	FilesPutAway bool `json:"files_put_away,omitempty"`
	// Whether the job's thread was told once that the agent runs in secure mode.
	SecureModeTold bool `json:"secure_mode_told,omitempty"`
	// The branch the thread was last told holds the job's work with no PR open. When the agent pushed the work
	// itself and opened no PR, the thread is told so once for each branch.
	WorkSavedTold string `json:"work_saved_told,omitempty"`
	// Only a job laid out in a job folder has repos; every other job is saved without the key, as before.
	Repos []jobRepoOf0145 `json:"repos,omitempty"`
	// Whether the thread of a job laid out in a job folder was told once that files outside its repo folders
	// are not saved to GitHub.
	OutsideFilesTold bool `json:"outside_files_told,omitempty"`
}

type jobRepoOf0145 struct {
	Repo         string `json:"repo"` // as in acme/api
	ClonePath    string `json:"clone_path"`
	WorktreePath string `json:"worktree_path"`
	// The branch the repo's work was last saved on, or looked up on.
	BranchName string `json:"branch_name"`
	// The PRs found for the repo; each got its "Agent opened a pull request" message once.
	PullRequests []JobPullRequest `json:"pull_requests,omitempty"`
	// Whether the repo's last save left all its work on GitHub. Work found in the repo before a turn is the
	// job's only while this is false, so a version that drops the key leaves the work to the job.
	WorkOnGitHub bool `json:"work_on_github,omitempty"`
	// Whether the repo's last save that failed left none of its files in the folder: they were committed.
	// Files found there later are then not the job's.
	FilesPutAway bool `json:"files_put_away,omitempty"`
	// The could-not-save line last told for the repo: its reason, the commit the work was on and its files that
	// were not committed. The same failure of the same work is told once; new work or another reason is told again.
	CouldNotSaveTold string `json:"could_not_save_told,omitempty"`
	// The branch the thread was last told holds the repo's work with no PR open, as WorkSavedTold of a job.
	WorkSavedTold string `json:"work_saved_told,omitempty"`
}

// persistedStateOf0145 is the part of the state file nairid 0.0.145 reads its jobs from.
type persistedStateOf0145 struct {
	AgentID string                    `json:"agent_id"`
	Jobs    map[string]*jobDataOf0145 `json:"jobs"`
}

const mergeRequestLink = "https://gitlab.example.com/group/sub/project/-/merge_requests/12"

// jobsOfEveryKind are a job on GitHub, a job folder job of repos on GitHub, and the same with their merge
// requests on GitLab, as this version keeps them.
func jobsOfEveryKind(withMergeRequests bool) map[string]JobData {
	began := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	oneRepo := JobData{
		JobID: "j1", BranchName: "nairid/fix-login", ClaudeSessionID: "ses_1", PullRequestID: "57",
		Status: JobStatusCompleted, Mode: AgentModeExecute, UpdatedAt: began.Add(time.Hour), StartedAt: began,
		LastTurnAt: began.Add(time.Hour), WorkSavedTold: "nairid/fix-login",
		PullRequests: []JobPullRequest{
			{Number: 41, URL: "https://github.com/acme/api/pull/41"},
			{Number: 57, URL: "https://github.com/acme/api/pull/57"},
		},
	}
	jobFolder := JobData{
		JobID: "j2", BranchName: "nairid/fix-both", WorktreePath: "/jobs/j2", ClaudeSessionID: "ses_2",
		Status: JobStatusCompleted, Mode: AgentModeExecute, UpdatedAt: began.Add(time.Hour), StartedAt: began,
		PullRequests: []JobPullRequest{},
		Repos: []JobRepo{
			{Repo: "acme/api", ClonePath: "/clones/api", WorktreePath: "/jobs/j2/api", BranchName: "nairid/fix-both",
				PullRequests: []JobPullRequest{{Number: 7, URL: "https://github.com/acme/api/pull/7"}}, WorkOnGitHub: true},
			{Repo: "acme/web", ClonePath: "/clones/web", WorktreePath: "/jobs/j2/web", BranchName: "nairid/fix-both"},
		},
	}
	if withMergeRequests {
		oneRepo.MergeRequestID = "12"
		oneRepo.MergeRequests = []JobPullRequest{{Number: 3, URL: ""}, {Number: 12, URL: mergeRequestLink}}
		jobFolder.Repos[1].MergeRequests = []JobPullRequest{{Number: 12, URL: mergeRequestLink}}
	}
	return map[string]JobData{oneRepo.JobID: oneRepo, jobFolder.JobID: jobFolder}
}

func writeJobs(t *testing.T, jobs map[string]JobData) string {
	t.Helper()
	statePath := filepath.Join(t.TempDir(), "state.json")
	state := NewAppState("agent", statePath)
	for id, job := range jobs {
		if err := state.UpdateJobData(id, job); err != nil {
			t.Fatal(err)
		}
	}
	return statePath
}

func readAs[T any](t *testing.T, statePath string) T {
	t.Helper()
	data, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var read T
	if err := json.Unmarshal(data, &read); err != nil {
		t.Fatalf("the file does not read: %v", err)
	}
	return read
}

type jobKeys = map[string]json.RawMessage

// The file this version writes with merge requests in it has every key of 0.0.145 written as a file without
// them has it, and the merge requests only under their own new keys.
func TestTheMergeRequestsGoOnlyUnderNewKeys(t *testing.T) {
	with := readAs[struct{ Jobs map[string]jobKeys }](t, writeJobs(t, jobsOfEveryKind(true)))
	without := readAs[struct{ Jobs map[string]jobKeys }](t, writeJobs(t, jobsOfEveryKind(false)))

	for id, job := range without.Jobs {
		withMergeRequests := with.Jobs[id]
		for key, value := range job {
			if string(withMergeRequests[key]) != string(value) && key != "repos" {
				t.Errorf("job %s: %s is written as %s, want %s as without merge requests", id, key, withMergeRequests[key], value)
			}
		}
		for key := range withMergeRequests {
			if _, known := job[key]; !known && key != "merge_request_id" && key != "merge_requests" {
				t.Errorf("job %s: the key %s is new", id, key)
			}
		}
		var reposWith, reposWithout []jobKeys
		_ = json.Unmarshal(withMergeRequests["repos"], &reposWith)
		_ = json.Unmarshal(job["repos"], &reposWithout)
		if len(reposWith) != len(reposWithout) {
			t.Fatalf("job %s: %d repos, want %d", id, len(reposWith), len(reposWithout))
		}
		for i, repo := range reposWithout {
			for key, value := range repo {
				if string(reposWith[i][key]) != string(value) {
					t.Errorf("job %s, repo %d: %s is written as %s, want %s", id, i, key, reposWith[i][key], value)
				}
			}
			for key := range reposWith[i] {
				if _, known := repo[key]; !known && key != "merge_requests" {
					t.Errorf("job %s, repo %d: the key %s is new", id, i, key)
				}
			}
		}
	}
	if string(with.Jobs["j1"]["merge_request_id"]) != `"12"` {
		t.Errorf("merge_request_id is written as %s", with.Jobs["j1"]["merge_request_id"])
	}
	for _, key := range []string{"merge_request_id", "merge_requests"} {
		if _, written := without.Jobs["j1"][key]; written {
			t.Errorf("a job with no merge request has the key %s", key)
		}
	}
}

// After a rollback, 0.0.145 loads the file this version wrote with merge requests, and reads every field it
// knows as it reads them from a file without merge requests. What 0.0.145 writes back loads here again.
func TestAFileWithMergeRequestsLoadsInNairid0145(t *testing.T) {
	statePath := writeJobs(t, jobsOfEveryKind(true))
	old := readAs[persistedStateOf0145](t, statePath)
	want := readAs[persistedStateOf0145](t, writeJobs(t, jobsOfEveryKind(false)))

	if !reflect.DeepEqual(old, want) {
		t.Errorf("0.0.145 reads\n%+v\nwant\n%+v", old, want)
	}
	if job := old.Jobs["j1"]; job == nil || job.PullRequestID != "57" || len(job.PullRequests) != 2 || job.PullRequests[1].URL != "https://github.com/acme/api/pull/57" {
		t.Errorf("0.0.145 reads the GitHub job as %+v", job)
	}

	data, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState after 0.0.145 wrote the file: %v", err)
	}
	job := loaded.Jobs["j1"]
	if job.PullRequestID != "57" || !reflect.DeepEqual(job.PullRequests, jobsOfEveryKind(false)["j1"].PullRequests) {
		t.Errorf("the GitHub job came back as %+v", job)
	}
	if job.MergeRequestID != "" || job.MergeRequests != nil || loaded.Jobs["j2"].Repos[1].MergeRequests != nil {
		t.Errorf("merge requests came back from a file 0.0.145 wrote: %+v", job)
	}
}

// A file 0.0.145 wrote loads with every job as it wrote it, and no merge requests.
func TestAFileOfNairid0145LoadsWithNoMergeRequests(t *testing.T) {
	written := readAs[persistedStateOf0145](t, writeJobs(t, jobsOfEveryKind(false)))
	statePath := filepath.Join(t.TempDir(), "state.json")
	data, err := json.Marshal(written)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, data, 0o644); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}

	for id, want := range jobsOfEveryKind(false) {
		if got := loaded.Jobs[id]; got == nil || !reflect.DeepEqual(*got, want) {
			t.Errorf("job %s loaded as\n%+v\nwant\n%+v", id, got, want)
		}
	}
}

func TestTheMergeRequestsThisVersionSavedLoadAgain(t *testing.T) {
	saved := jobsOfEveryKind(true)
	loaded, err := LoadState(writeJobs(t, saved))
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range saved {
		if got := loaded.Jobs[id]; got == nil || !reflect.DeepEqual(*got, want) {
			t.Errorf("job %s loaded as\n%+v\nwant\n%+v", id, got, want)
		}
	}
}

func TestWithMergeRequest(t *testing.T) {
	known := []JobPullRequest{{Number: 3, URL: "https://gitlab.example.com/group/sub/project/-/merge_requests/3"}}

	added := WithMergeRequest(known, "12", mergeRequestLink)
	want := []JobPullRequest{known[0], {Number: 12, URL: mergeRequestLink}}
	if !reflect.DeepEqual(added, want) {
		t.Errorf("adding 12 gave %+v, want %+v", added, want)
	}
	added[0].URL = "changed"
	if known[0].URL != "https://gitlab.example.com/group/sub/project/-/merge_requests/3" {
		t.Error("the list passed in was changed")
	}
	for _, id := range []string{"3", "none", "", "0", "-3", "abc"} {
		if got := WithMergeRequest(known, id, mergeRequestLink); !reflect.DeepEqual(got, known) {
			t.Errorf("merge request %q gave %+v, want the list unchanged", id, got)
		}
	}
}

func TestStoredMergeRequestsCannotBeChangedThroughACopy(t *testing.T) {
	writes := map[string]func(state *AppState, job JobData) error{
		"UpdateJobData": func(state *AppState, job JobData) error { return state.UpdateJobData(job.JobID, job) },
		"CompleteTurn":  func(state *AppState, job JobData) error { return state.CompleteTurn(job, nil, time.Now()) },
		"Restore": func(state *AppState, job JobData) error {
			return state.Restore(map[string]*JobData{job.JobID: &job}, nil, nil, nil)
		},
		"ChangeJob": func(state *AppState, job JobData) error {
			if err := state.UpdateJobData(job.JobID, JobData{JobID: job.JobID}); err != nil {
				return err
			}
			_, err := state.ChangeJob(job.JobID, func(stored *JobData) { stored.MergeRequests = job.MergeRequests })
			return err
		},
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			state := NewAppState("agent", filepath.Join(t.TempDir(), "state.json"))
			list := []JobPullRequest{{Number: 12, URL: mergeRequestLink}}
			repoList := []JobPullRequest{{Number: 12, URL: mergeRequestLink}}
			job := JobData{JobID: "j1", ProcessedMessageID: "cmsg_1", BranchName: "b", WorktreePath: "/jobs/j1", MergeRequests: list,
				Repos: []JobRepo{{Repo: "group/project", WorktreePath: "/jobs/j1/project", MergeRequests: repoList}}}
			if name == "ChangeJob" {
				job.Repos = nil
			}
			if err := write(state, job); err != nil {
				t.Fatal(err)
			}

			list[0].Number = 99
			repoList[0].Number = 99
			copied, _ := state.GetJobData("j1")
			copied.MergeRequests[0].Number = 98
			if len(copied.Repos) > 0 {
				copied.Repos[0].MergeRequests[0].Number = 98
			}

			stored, _ := state.GetJobData("j1")
			if stored.MergeRequests[0].Number != 12 {
				t.Errorf("the stored merge request is now !%d, want !12", stored.MergeRequests[0].Number)
			}
			if len(stored.Repos) > 0 && stored.Repos[0].MergeRequests[0].Number != 12 {
				t.Errorf("the stored merge request of the repo is now !%d, want !12", stored.Repos[0].MergeRequests[0].Number)
			}
		})
	}
}
