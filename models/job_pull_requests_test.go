package models

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// oldJobData is JobData as nairid 0.0.142 has it: the last version without the list of PRs, and the
// one a rollback goes back to.
type oldJobData struct {
	JobID              string          `json:"job_id"`
	BranchName         string          `json:"branch_name"`
	WorktreePath       string          `json:"worktree_path,omitempty"`
	ClaudeSessionID    string          `json:"claude_session_id"`
	PullRequestID      string          `json:"pull_request_id"`
	LastMessage        string          `json:"last_message"`
	ProcessedMessageID string          `json:"processed_message_id"`
	MessageLink        string          `json:"message_link"`
	Status             JobStatus       `json:"status"`
	Mode               AgentMode       `json:"mode"`
	SystemPrompt       string          `json:"system_prompt,omitempty"`
	ReasoningEffort    string          `json:"reasoning_effort,omitempty"`
	EffortModel        string          `json:"effort_model,omitempty"`
	SessionTimeoutMs   int64           `json:"session_timeout_ms,omitempty"`
	StartPayload       json.RawMessage `json:"start_payload,omitempty"`
	UpdatedAt          time.Time       `json:"updated_at"`
}

type oldPersistedState struct {
	AgentID        string                    `json:"agent_id"`
	Jobs           map[string]*oldJobData    `json:"jobs"`
	QueuedMessages map[string]*QueuedMessage `json:"queued_messages"`
	SeenMessages   map[string]time.Time      `json:"seen_messages,omitempty"`
	DoneMessages   map[string]time.Time      `json:"done_messages,omitempty"`
	Outbox         map[string]*OutboxMessage `json:"outbox,omitempty"`
}

// writeOldState writes a state file the way nairid 0.0.142 writes it.
func writeOldState(t *testing.T, statePath string, job oldJobData) {
	t.Helper()
	data, err := json.MarshalIndent(oldPersistedState{AgentID: "agent", Jobs: map[string]*oldJobData{job.JobID: &job}}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertBegunWhenLoaded(t *testing.T, job *JobData, loadStarted, loadEnded time.Time) {
	t.Helper()
	if job.StartedAt.Before(loadStarted) || job.StartedAt.After(loadEnded) {
		t.Errorf("StartedAt = %v, want the time of the load, between %v and %v", job.StartedAt, loadStarted, loadEnded)
	}
}

func TestLoadState_AJobFromTheOlderVersionGetsItsPRInTheList(t *testing.T) {
	for _, tc := range []struct {
		pullRequestID string
		want          []JobPullRequest
	}{
		{pullRequestID: "41", want: []JobPullRequest{{Number: 41}}},
		{pullRequestID: "none", want: nil},
		{pullRequestID: "", want: nil},
	} {
		t.Run("pull_request_id "+tc.pullRequestID, func(t *testing.T) {
			statePath := filepath.Join(t.TempDir(), "state.json")
			writeOldState(t, statePath, oldJobData{
				JobID: "j1", BranchName: "nairid/fix-login", ClaudeSessionID: "ses_1", PullRequestID: tc.pullRequestID,
				Status: JobStatusCompleted, Mode: AgentModeExecute, UpdatedAt: time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC),
			})

			loadStarted := time.Now()
			loaded, err := LoadState(statePath)
			loadEnded := time.Now()
			if err != nil {
				t.Fatalf("LoadState: %v", err)
			}

			job := loaded.Jobs["j1"]
			if !reflect.DeepEqual(job.PullRequests, tc.want) {
				t.Errorf("PullRequests = %+v, want %+v", job.PullRequests, tc.want)
			}
			if job.PullRequestID != tc.pullRequestID {
				t.Errorf("PullRequestID = %q, want it kept as %q", job.PullRequestID, tc.pullRequestID)
			}
			assertBegunWhenLoaded(t, job, loadStarted, loadEnded)
		})
	}
}

func TestLoadState_KeepsTheListAndTheStartThisVersionSaved(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	saved := JobData{
		JobID: "j1", BranchName: "nairid/fix-login", ClaudeSessionID: "ses_1", PullRequestID: "57",
		Status:    JobStatusCompleted,
		StartedAt: time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC),
		PullRequests: []JobPullRequest{
			{Number: 41, URL: "https://github.com/acme/api/pull/41"},
			{Number: 57, URL: "https://github.com/acme/api/pull/57"},
		},
	}
	if err := NewAppState("agent", statePath).UpdateJobData("j1", saved); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}

	job := loaded.Jobs["j1"]
	if !reflect.DeepEqual(job.PullRequests, saved.PullRequests) {
		t.Errorf("PullRequests = %+v, want %+v", job.PullRequests, saved.PullRequests)
	}
	if !job.StartedAt.Equal(saved.StartedAt) {
		t.Errorf("StartedAt = %v, want %v", job.StartedAt, saved.StartedAt)
	}
}

// After a rollback, 0.0.142 must load the file this version wrote: a key whose type changed would set
// the whole file aside and forget every job.
func TestAStateFileOfThisVersionLoadsInTheOlderVersion(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	if err := NewAppState("agent", statePath).UpdateJobData("j1", JobData{
		JobID: "j1", BranchName: "nairid/fix-login", ClaudeSessionID: "ses_1", PullRequestID: "57",
		Status: JobStatusCompleted, Mode: AgentModeExecute,
		StartedAt: time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC),
		PullRequests: []JobPullRequest{
			{Number: 41, URL: "https://github.com/acme/api/pull/41"},
			{Number: 57, URL: "https://github.com/acme/api/pull/57"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}

	var keys struct {
		Jobs map[string]map[string]any `json:"jobs"`
	}
	if err := json.Unmarshal(written, &keys); err != nil {
		t.Fatal(err)
	}
	if id, isString := keys.Jobs["j1"]["pull_request_id"].(string); !isString || id != "57" {
		t.Errorf("pull_request_id is written as %#v, want the string \"57\"", keys.Jobs["j1"]["pull_request_id"])
	}

	// 0.0.142 reads the file with a plain json.Unmarshal into its own types.
	var old oldPersistedState
	if err := json.Unmarshal(written, &old); err != nil {
		t.Fatalf("0.0.142 could not read the file: %v", err)
	}
	oldJob := old.Jobs["j1"]
	if oldJob == nil || oldJob.PullRequestID != "57" || oldJob.BranchName != "nairid/fix-login" || oldJob.ClaudeSessionID != "ses_1" {
		t.Fatalf("0.0.142 read the job as %+v", oldJob)
	}

	// 0.0.142 writes back only the keys it knows; this version then loads the file again.
	writeOldState(t, statePath, *oldJob)
	loadStarted := time.Now()
	loaded, err := LoadState(statePath)
	loadEnded := time.Now()
	if err != nil {
		t.Fatalf("LoadState after the older version wrote the file: %v", err)
	}
	job := loaded.Jobs["j1"]
	if want := []JobPullRequest{{Number: 57}}; !reflect.DeepEqual(job.PullRequests, want) {
		t.Errorf("PullRequests = %+v, want %+v", job.PullRequests, want)
	}
	assertBegunWhenLoaded(t, job, loadStarted, loadEnded)
}

func TestWithPullRequest(t *testing.T) {
	known := []JobPullRequest{{Number: 41, URL: "https://github.com/acme/api/pull/41"}}

	added := WithPullRequest(known, "57", "https://github.com/acme/api/pull/57")
	want := []JobPullRequest{known[0], {Number: 57, URL: "https://github.com/acme/api/pull/57"}}
	if !reflect.DeepEqual(added, want) {
		t.Errorf("adding 57 gave %+v, want %+v", added, want)
	}
	added[0].URL = "changed"
	if known[0].URL != "https://github.com/acme/api/pull/41" {
		t.Error("the list passed in was changed")
	}

	for _, id := range []string{"41", "none", "", "0", "-3", "abc"} {
		if got := WithPullRequest(known, id, "https://github.com/acme/api/pull/x"); !reflect.DeepEqual(got, known) {
			t.Errorf("pull_request_id %q gave %+v, want the list unchanged", id, got)
		}
	}
}

func TestStoredPRListCannotBeChangedThroughACopy(t *testing.T) {
	state := NewAppState("agent", filepath.Join(t.TempDir(), "state.json"))
	if err := state.UpdateJobData("j1", JobData{
		JobID: "j1", PullRequests: []JobPullRequest{{Number: 41, URL: "https://github.com/acme/api/pull/41"}},
	}); err != nil {
		t.Fatal(err)
	}

	job, _ := state.GetJobData("j1")
	job.PullRequests[0].Number = 99
	all := state.GetAllJobs()
	all["j1"].PullRequests[0].Number = 98

	if stored, _ := state.GetJobData("j1"); stored.PullRequests[0].Number != 41 {
		t.Errorf("the stored PR is now #%d, want #41", stored.PullRequests[0].Number)
	}
}

func TestAWriteKeepsNoLinkToTheCallersList(t *testing.T) {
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
			list := []JobPullRequest{{Number: 41, URL: "https://github.com/acme/api/pull/41"}}
			if err := write(state, JobData{JobID: "j1", ProcessedMessageID: "cmsg_1", PullRequests: list}); err != nil {
				t.Fatal(err)
			}

			list[0].Number = 99

			if stored, _ := state.GetJobData("j1"); stored.PullRequests[0].Number != 41 {
				t.Errorf("the stored PR is now #%d, want #41", stored.PullRequests[0].Number)
			}
		})
	}
}

func TestAnEmptyListIsSavedAndStaysEmptyAfterARestart(t *testing.T) {
	for name, list := range map[string][]JobPullRequest{"empty list": {}, "no list": nil} {
		t.Run(name, func(t *testing.T) {
			statePath := filepath.Join(t.TempDir(), "state.json")
			if err := NewAppState("agent", statePath).UpdateJobData("j1", JobData{
				JobID: "j1", PullRequestID: "41", Status: JobStatusCompleted, PullRequests: list,
			}); err != nil {
				t.Fatal(err)
			}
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
			if saved := string(keys.Jobs["j1"]["pull_requests"]); saved != "[]" {
				t.Errorf("pull_requests is saved as %q, want []", saved)
			}

			loaded, err := LoadState(statePath)
			if err != nil {
				t.Fatalf("LoadState: %v", err)
			}
			if job := loaded.Jobs["j1"]; job.PullRequests == nil || len(job.PullRequests) != 0 {
				t.Errorf("PullRequests = %#v, want an empty list, not one rebuilt from pull_request_id", job.PullRequests)
			}

			var old oldPersistedState
			if err := json.Unmarshal(written, &old); err != nil || old.Jobs["j1"] == nil || old.Jobs["j1"].PullRequestID != "41" {
				t.Errorf("0.0.142 could not read the file: %v", err)
			}
		})
	}
}

func TestOnlyTheGitHubLinkToThatPRIsKeptAsItsURL(t *testing.T) {
	for _, tc := range []struct {
		output string
		want   string
	}{
		{output: "https://github.com/acme/api/pull/57", want: "https://github.com/acme/api/pull/57"},
		{output: "Warning: 1 uncommitted change\nhttps://github.com/acme/api/pull/57", want: ""},
		{output: "https://github.com/acme/api/pull/56", want: ""},
		{output: "http://github.com/acme/api/pull/57", want: ""},
		{output: "https://github.example.com/acme/api/pull/57", want: ""},
		{output: "https://github.com/acme/api/pull/57/files", want: ""},
		{output: "https://github.com/acme/api/issues/57", want: ""},
		{output: "", want: ""},
	} {
		got := WithPullRequest(nil, "57", tc.output)
		if want := []JobPullRequest{{Number: 57, URL: tc.want}}; !reflect.DeepEqual(got, want) {
			t.Errorf("output %q gave %+v, want %+v", tc.output, got, want)
		}
	}
}
