package models

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"nairid/core/log"
)

// RepositoryContext encapsulates information about the git repository being worked on
type RepositoryContext struct {
	// RepoPath is the absolute path to the git repository (empty if no-repo mode)
	RepoPath string
	// IsRepoMode indicates whether nairid is operating in repository mode
	IsRepoMode bool
	// RepositoryIdentifier is the owner/repo-name format identifier (e.g., "anthropics/nairid")
	RepositoryIdentifier string
}

// JobStatus represents the current state of a job
type JobStatus string

const (
	JobStatusInProgress JobStatus = "in_progress"
	JobStatusCompleted  JobStatus = "completed"
	JobStatusFailed     JobStatus = "failed" // Job failed due to unrecoverable error (e.g., Claude session crash)
)

// JobData tracks the state of a specific job/conversation
type JobData struct {
	JobID           string `json:"job_id"`
	BranchName      string `json:"branch_name"`
	WorktreePath    string `json:"worktree_path,omitempty"` // Path to the job's git worktree (empty if using main repo)
	ClaudeSessionID string `json:"claude_session_id"`
	PullRequestID   string `json:"pull_request_id"` // GitHub PR number (e.g., "123") - empty if no PR created yet
	// SlackTools came with LastMessage.
	SlackTools *SlackToolsOffer `json:"slack_tools,omitempty"`
	// SessionHasSlackTools: the session's last turn had the Slack tools, and was told that only they reach people.
	SessionHasSlackTools bool      `json:"session_has_slack_tools,omitempty"`
	LastMessage          string    `json:"last_message"`               // The last message sent to Claude for this job
	ProcessedMessageID   string    `json:"processed_message_id"`       // ID of the chat platform message being processed
	MessageLink          string    `json:"message_link"`               // Link to the original chat message
	Status               JobStatus `json:"status"`                     // Current status of the job: "in_progress" or "completed"
	Mode                 AgentMode `json:"mode"`                       // "execute" or "ask" - determines if agent can modify files
	SystemPrompt         string    `json:"system_prompt,omitempty"`    // The first message's instructions, to start the job over when it has no session or its session is gone
	ReasoningEffort      string    `json:"reasoning_effort,omitempty"` // CLI effort level the backend sent when the conversation started; empty = model default
	EffortModel          string    `json:"effort_model,omitempty"`     // --model id the level was checked against; it applies only while the agent runs that model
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
	Repos []JobRepo `json:"repos,omitempty"`
	// Whether the thread of a job laid out in a job folder was told once that files outside its repo folders
	// are not saved to GitHub.
	OutsideFilesTold bool `json:"outside_files_told,omitempty"`
	// Links of the PRs the job's thread was told the agent opened, in any repository and on any branch.
	AnnouncedPullRequests []string `json:"announced_pull_requests,omitempty"`
	// PRs that seem opened by the agent and that the thread was not told about yet.
	PullRequestsToTell []PullRequestToTell `json:"pull_requests_to_tell,omitempty"`
}

// PullRequestToTell is a PR that a tool call of the job seems to have opened, or that is new on its branch.
type PullRequestToTell struct {
	URL string `json:"url"`
	// Certain: the tool call leaves no doubt. Confirmed: GitHub was asked already.
	Certain   bool `json:"certain,omitempty"`
	Confirmed bool `json:"confirmed,omitempty"`
	// TurnBegan is when the turn of the tool call began.
	TurnBegan time.Time `json:"turn_began,omitzero"`
}

// KnowsPullRequest says whether the job had the PR behind url already, or its thread was told about it.
func (job JobData) KnowsPullRequest(url string) bool {
	isIt := func(known JobPullRequest) bool { return strings.EqualFold(known.URL, url) }
	return job.WasAnnounced(url) || slices.ContainsFunc(job.PullRequests, isIt) ||
		slices.ContainsFunc(job.Repos, func(repo JobRepo) bool { return slices.ContainsFunc(repo.PullRequests, isIt) })
}

func (job JobData) WasAnnounced(url string) bool {
	return slices.ContainsFunc(job.AnnouncedPullRequests, func(known string) bool { return strings.EqualFold(known, url) })
}

// keepTold takes over what the stored job says about told PRs: a turn stores the job as it was at its start.
func (job *JobData) keepTold(stored *JobData) {
	if stored == nil {
		return
	}
	job.AnnouncedPullRequests = stored.AnnouncedPullRequests
	job.PullRequestsToTell = stored.PullRequestsToTell
}

// JobRepo is one repo of a job in a job folder.
type JobRepo struct {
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

// TurnCutShortOnAnOlderVersion: 0.0.143 and earlier saved a running turn as in progress and knew no
// last_turn_at, which this version writes with every turn. Such a turn was cut short, for example by the
// restart of the update, and the edits it left in the job's folder are the job's.
func (job JobData) TurnCutShortOnAnOlderVersion() bool {
	return job.Status == JobStatusInProgress && job.LastTurnAt.IsZero()
}

// MayHoldUnsavedWork: the job's last turn may have left work in its folder that is not on GitHub.
func (job JobData) MayHoldUnsavedWork() bool {
	return job.UnsavedWork || job.TurnCutShortOnAnOlderVersion()
}

// TurnBeganAt orders the turns in the repository that all jobs share. A turn an older version left in
// progress began when that version last wrote it: after every turn it finished, before any of this version.
func (job JobData) TurnBeganAt() time.Time {
	if job.TurnCutShortOnAnOlderVersion() {
		return job.UpdatedAt
	}
	return job.LastTurnAt
}

type JobPullRequest struct {
	Number int    `json:"number"`
	URL    string `json:"url,omitempty"`
}

// WithPullRequest adds the PR named by a pull_request_id value, unless the list has it already.
// The values "none" and "" mean that no PR is known, and add nothing.
func WithPullRequest(pullRequests []JobPullRequest, pullRequestID, url string) []JobPullRequest {
	number, err := strconv.Atoi(pullRequestID)
	if err != nil || number <= 0 {
		return pullRequests
	}
	if slices.ContainsFunc(pullRequests, func(known JobPullRequest) bool { return known.Number == number }) {
		return pullRequests
	}
	return append(slices.Clone(pullRequests), JobPullRequest{Number: number, URL: gitHubURLOfPullRequest(url, number)})
}

var gitHubPullRequestURL = regexp.MustCompile(`^https://github\.com/[^/\s]+/[^/\s]+/pull/([0-9]+)$`)

// gitHubURLOfPullRequest gives "" for anything but the link to that PR: gh's output can hold more than the link.
func gitHubURLOfPullRequest(url string, number int) string {
	match := gitHubPullRequestURL.FindStringSubmatch(url)
	if match == nil || match[1] != strconv.Itoa(number) {
		return ""
	}
	return url
}

// storedPullRequests keeps a caller from changing the stored list, and is never nil, so the file
// says "no PRs" instead of looking like a job an older version wrote.
func storedPullRequests(pullRequests []JobPullRequest) []JobPullRequest {
	if pullRequests == nil {
		return []JobPullRequest{}
	}
	return slices.Clone(pullRequests)
}

// Older versions saved only pull_request_id, and not when the job began.
func (job *JobData) addWhatOlderVersionsDidNotSave(loadedAt time.Time) {
	if job.PullRequests == nil {
		job.PullRequests = WithPullRequest(nil, job.PullRequestID, "")
	}
	if job.StartedAt.IsZero() {
		job.StartedAt = loadedAt
	}
}

// copyOfJob keeps callers from changing the stored job. StartPayload is only ever replaced whole.
func copyOfJob(job *JobData) JobData {
	copied := *job
	copied.PullRequests = slices.Clone(job.PullRequests)
	copied.Repos = copyOfRepos(job.Repos)
	copied.AnnouncedPullRequests = slices.Clone(job.AnnouncedPullRequests)
	copied.PullRequestsToTell = slices.Clone(job.PullRequestsToTell)
	return copied
}

func copyOfRepos(repos []JobRepo) []JobRepo {
	copied := slices.Clone(repos)
	for i := range copied {
		copied[i].PullRequests = slices.Clone(copied[i].PullRequests)
	}
	return copied
}

// An older version reads only the job's own branch and folder. With the branch name and the job folder there,
// it ends the job with an error at its next turn: an empty branch name would crash it, and the folder of one
// repo would let it go on in that repo alone.
func checkJobFolderJob(job JobData) error {
	if len(job.Repos) == 0 {
		return nil
	}
	if job.BranchName == "" {
		return fmt.Errorf("job %s has repos but no branch name", job.JobID)
	}
	for _, repo := range job.Repos {
		inside, err := filepath.Rel(job.WorktreePath, repo.WorktreePath)
		if job.WorktreePath == "" || err != nil || inside == "." || !filepath.IsLocal(inside) {
			return fmt.Errorf("job %s has repos, so its folder must be the job folder that holds them, not %q",
				job.JobID, job.WorktreePath)
		}
	}
	return nil
}

// QueuedMessage represents a message that has been queued for processing but not yet started
type QueuedMessage struct {
	ProcessedMessageID string    `json:"processed_message_id"` // Unique identifier per chat message
	JobID              string    `json:"job_id"`               // Which conversation this belongs to
	MessageType        string    `json:"message_type"`         // "start_conversation_v1" or "user_message_v1"
	Message            string    `json:"message"`              // User's message text
	MessageLink        string    `json:"message_link"`         // Link to original chat message
	QueuedAt           time.Time `json:"queued_at"`            // When queued (for ordering)
	// The whole message payload, so recovery replays mode, attachments and history too.
	// Empty in entries written before it was added.
	Payload json.RawMessage `json:"payload,omitempty"`
}

// OutboxMessage is a reply that has not reached the backend yet. It is kept until a send
// succeeds, so a restart or a backend outage delays it instead of losing it.
type OutboxMessage struct {
	ID       string          `json:"id"`
	Event    string          `json:"event"`
	Data     json.RawMessage `json:"data"`
	QueuedAt time.Time       `json:"queued_at"`
	// Files are uploaded before the reply is sent. nairid keeps their content on disk until then.
	Files []UnsentFile `json:"files,omitempty"`
}

// UnsentFile is a file of a reply whose upload failed and is tried again.
type UnsentFile struct {
	Name     string `json:"name"`
	StoredAs string `json:"stored_as"` // its name in the reply's folder of unsent files
	Failures int    `json:"failures,omitempty"`
}

// PersistedState represents the state that gets persisted to disk
type PersistedState struct {
	AgentID        string                    `json:"agent_id"`
	Jobs           map[string]*JobData       `json:"jobs"`
	QueuedMessages map[string]*QueuedMessage `json:"queued_messages"` // Key: ProcessedMessageID
	// Written by versions before done_messages; read once to migrate, never written.
	SeenMessages map[string]time.Time `json:"seen_messages,omitempty"`
	// ProcessedMessageID → when its turn finished. Redeliveries of these are acked, not rerun.
	DoneMessages map[string]time.Time      `json:"done_messages,omitempty"`
	Outbox       map[string]*OutboxMessage `json:"outbox,omitempty"`
	// ProcessedMessageID → a start that waits for its job folder. Written only while one waits.
	WaitingStarts map[string]WaitingStart `json:"waiting_starts,omitempty"`
	// Closed jobs whose folder is removed. A later message continues one in its saved session.
	EndedJobs map[string]*JobData `json:"ended_jobs,omitempty"`
}

// WaitingStart is a start that waits for its job folder: since when, and whether its thread was told.
type WaitingStart struct {
	Since time.Time `json:"since"`
	Told  bool      `json:"told,omitempty"`
}

// LoadedState represents the result of loading persisted state from disk
type LoadedState struct {
	AgentID        string
	Jobs           map[string]*JobData
	QueuedMessages map[string]*QueuedMessage
	SeenMessages   map[string]time.Time
	DoneMessages   map[string]time.Time
	Outbox         map[string]*OutboxMessage
	WaitingStarts  map[string]WaitingStart
	EndedJobs      map[string]*JobData
	Loaded         bool // Indicates whether state was successfully loaded from disk
}

// AppState manages the state of all active jobs
type AppState struct {
	agentID        string
	jobs           map[string]*JobData
	queuedMessages map[string]*QueuedMessage
	doneMessages   map[string]time.Time
	outbox         map[string]*OutboxMessage
	waitingStarts  map[string]WaitingStart
	endedJobs      map[string]*JobData
	statePath      string
	repoContext    *RepositoryContext
	mutex          sync.RWMutex
}

// NewAppState creates a new AppState instance
func NewAppState(agentID string, statePath string) *AppState {
	return &AppState{
		agentID:        agentID,
		jobs:           make(map[string]*JobData),
		queuedMessages: make(map[string]*QueuedMessage),
		doneMessages:   make(map[string]time.Time),
		outbox:         make(map[string]*OutboxMessage),
		waitingStarts:  make(map[string]WaitingStart),
		endedJobs:      make(map[string]*JobData),
		statePath:      statePath,
		repoContext:    &RepositoryContext{}, // Initialize with empty context
	}
}

// SetRepositoryContext sets the repository context for this app state
func (a *AppState) SetRepositoryContext(ctx *RepositoryContext) {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	a.repoContext = ctx
}

// GetRepositoryContext returns a copy of the repository context
func (a *AppState) GetRepositoryContext() *RepositoryContext {
	a.mutex.RLock()
	defer a.mutex.RUnlock()
	if a.repoContext == nil {
		return &RepositoryContext{}
	}
	return &RepositoryContext{
		RepoPath:             a.repoContext.RepoPath,
		IsRepoMode:           a.repoContext.IsRepoMode,
		RepositoryIdentifier: a.repoContext.RepositoryIdentifier,
	}
}

// GetAgentID returns the agent ID
func (a *AppState) GetAgentID() string {
	a.mutex.RLock()
	defer a.mutex.RUnlock()
	return a.agentID
}

// UpdateJobData updates or creates job data for a given JobID
func (a *AppState) UpdateJobData(jobID string, data JobData) error {
	if err := checkJobFolderJob(data); err != nil {
		return err
	}
	a.mutex.Lock()
	defer a.mutex.Unlock()
	data.PullRequests = storedPullRequests(data.PullRequests)
	data.Repos = copyOfRepos(data.Repos)
	data.keepTold(a.jobs[jobID])
	a.jobs[jobID] = &data

	// Persist state after updating
	if err := a.persistStateLocked(); err != nil {
		return fmt.Errorf("failed to persist state: %w", err)
	}

	return nil
}

// ChangeJob changes an existing job under the lock, for callers whose copy of the job may be older
// than what is stored. Returns false if the job no longer exists.
func (a *AppState) ChangeJob(jobID string, change func(job *JobData)) (bool, error) {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	data, exists := a.jobs[jobID]
	if !exists {
		return false, nil
	}
	change(data)
	data.PullRequests = storedPullRequests(data.PullRequests)

	if err := a.persistStateLocked(); err != nil {
		return true, fmt.Errorf("failed to persist state: %w", err)
	}

	return true, nil
}

// GetJobData retrieves job data for a given JobID
// FailJobIfInProgress marks the job failed only while it is still in progress for this message,
// so an old turn unwinding after a newer one took the job cannot fail the newer one.
func (a *AppState) FailJobIfInProgress(jobID, processedMessageID string) (bool, error) {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	data, exists := a.jobs[jobID]
	if !exists || data.Status != JobStatusInProgress || data.ProcessedMessageID != processedMessageID {
		return false, nil
	}
	data.Status = JobStatusFailed
	data.LastMessage = ""
	data.UpdatedAt = time.Now()

	if err := a.persistStateLocked(); err != nil {
		return true, fmt.Errorf("failed to persist state: %w", err)
	}

	return true, nil
}

func (a *AppState) GetJobData(jobID string) (*JobData, bool) {
	a.mutex.RLock()
	defer a.mutex.RUnlock()
	data, exists := a.jobs[jobID]
	if !exists {
		return nil, false
	}
	jobCopy := copyOfJob(data)
	return &jobCopy, true
}

// RemoveJob removes job data for a given JobID, also of an ended job. EndJob keeps a job that may go on.
func (a *AppState) RemoveJob(jobID string) error {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	delete(a.jobs, jobID)
	delete(a.endedJobs, jobID)

	// Persist state after removing
	if err := a.persistStateLocked(); err != nil {
		return fmt.Errorf("failed to persist state: %w", err)
	}

	return nil
}

// GetAllJobs returns a copy of all job data
func (a *AppState) GetAllJobs() map[string]JobData {
	a.mutex.RLock()
	defer a.mutex.RUnlock()
	result := make(map[string]JobData)
	for jobID, data := range a.jobs {
		result[jobID] = copyOfJob(data)
	}
	return result
}

// AddQueuedMessage adds a queued message to the state and persists it
func (a *AppState) AddQueuedMessage(msg QueuedMessage) error {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	a.queuedMessages[msg.ProcessedMessageID] = &msg

	// Persist state after adding
	if err := a.persistStateLocked(); err != nil {
		return fmt.Errorf("failed to persist state: %w", err)
	}

	return nil
}

// RemoveQueuedMessage removes a queued message from the state and persists
func (a *AppState) RemoveQueuedMessage(processedMessageID string) error {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	delete(a.queuedMessages, processedMessageID)

	// Persist state after removing
	if err := a.persistStateLocked(); err != nil {
		return fmt.Errorf("failed to persist state: %w", err)
	}

	return nil
}

// RemoveQueuedMessagesForJob removes all queued messages for a given job ID and persists
func (a *AppState) RemoveQueuedMessagesForJob(jobID string) error {
	a.mutex.Lock()
	defer a.mutex.Unlock()

	removed := 0
	for msgID, msg := range a.queuedMessages {
		if msg.JobID == jobID {
			delete(a.queuedMessages, msgID)
			removed++
		}
	}

	if removed == 0 {
		return nil
	}

	if err := a.persistStateLocked(); err != nil {
		return fmt.Errorf("failed to persist state: %w", err)
	}

	return nil
}

// GetAllQueuedMessages returns a copy of all queued messages
func (a *AppState) GetAllQueuedMessages() []QueuedMessage {
	a.mutex.RLock()
	defer a.mutex.RUnlock()
	result := make([]QueuedMessage, 0, len(a.queuedMessages))
	for _, msg := range a.queuedMessages {
		result = append(result, QueuedMessage{
			ProcessedMessageID: msg.ProcessedMessageID,
			JobID:              msg.JobID,
			MessageType:        msg.MessageType,
			Message:            msg.Message,
			MessageLink:        msg.MessageLink,
			QueuedAt:           msg.QueuedAt,
			Payload:            msg.Payload,
		})
	}
	return result
}

// FinishMessage is FinishMessages for one message.
func (a *AppState) FinishMessage(processedMessageID string, at time.Time) error {
	return a.FinishMessages([]string{processedMessageID}, at)
}

// FinishMessages records that the turn of these messages is over and takes them off the recovery
// queue, in one write so a crash cannot leave one queued but done, or gone but not done.
func (a *AppState) FinishMessages(processedMessageIDs []string, at time.Time) error {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	for _, id := range processedMessageIDs {
		a.doneMessages[id] = at
		delete(a.queuedMessages, id)
	}

	if err := a.persistStateLocked(); err != nil {
		return fmt.Errorf("failed to persist state: %w", err)
	}

	return nil
}

// CompleteTurn records a finished turn in one write: the job's final state, its reply waiting to
// be sent, and the message as done. Written apart, a crash between them gives a second reply:
// a job still in progress is run again, and a message not yet done is delivered again.
// steered are the messages that joined the turn; its reply answers them too.
func (a *AppState) CompleteTurn(data JobData, reply *OutboxMessage, at time.Time, steered ...string) error {
	if err := checkJobFolderJob(data); err != nil {
		return err
	}
	a.mutex.Lock()
	defer a.mutex.Unlock()
	job, hadJob := a.jobs[data.JobID]

	data.PullRequests = storedPullRequests(data.PullRequests)
	data.Repos = copyOfRepos(data.Repos)
	data.keepTold(job)
	a.jobs[data.JobID] = &data
	err := a.endTurnLocked(append([]string{data.ProcessedMessageID}, steered...), []*OutboxMessage{reply}, at)
	if err != nil {
		restoreEntry(a.jobs, data.JobID, job, hadJob)
	}
	return err
}

// FailTurn is CompleteTurn for a turn that failed: replies are what it answered before, if anything, and its error.
// The job is marked failed only while it is
// still in progress for this message.
func (a *AppState) FailTurn(jobID, processedMessageID string, replies []*OutboxMessage, at time.Time, steered ...string) error {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	job, hadJob := a.jobs[jobID]
	if hadJob && job.Status == JobStatusInProgress && job.ProcessedMessageID == processedMessageID {
		failed := *job
		failed.Status, failed.LastMessage, failed.UpdatedAt = JobStatusFailed, "", at
		a.jobs[jobID] = &failed
	}
	err := a.endTurnLocked(append([]string{processedMessageID}, steered...), replies, at)
	if err != nil {
		restoreEntry(a.jobs, jobID, job, hadJob)
	}
	return err
}

// TellPullRequests records that the job's thread is told about urls, in the write that also stores the message.
func (a *AppState) TellPullRequests(jobID string, urls []string, message *OutboxMessage) error {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	job, exists := a.jobs[jobID]
	if !exists {
		return fmt.Errorf("job %s is gone", jobID)
	}
	told := copyOfJob(job)
	told.AnnouncedPullRequests = append(told.AnnouncedPullRequests, urls...)
	told.PullRequestsToTell = nil
	a.jobs[jobID] = &told
	if message != nil {
		a.outbox[message.ID] = message
	}
	if err := a.persistStateLocked(); err != nil {
		a.jobs[jobID] = job
		if message != nil {
			delete(a.outbox, message.ID)
		}
		return fmt.Errorf("failed to persist state: %w", err)
	}
	return nil
}

// endTurnLocked marks the messages as done and stores the replies, in the write that also holds the caller's change.
func (a *AppState) endTurnLocked(messageIDs []string, replies []*OutboxMessage, at time.Time) error {
	replies = slices.DeleteFunc(slices.Clone(replies), func(reply *OutboxMessage) bool { return reply == nil })
	for _, reply := range replies {
		a.outbox[reply.ID] = reply
	}
	undo := make([]func(), 0, len(messageIDs))
	for _, id := range messageIDs {
		done, wasDone := a.doneMessages[id]
		queued, wasQueued := a.queuedMessages[id]
		undo = append(undo, func() {
			restoreEntry(a.doneMessages, id, done, wasDone)
			restoreEntry(a.queuedMessages, id, queued, wasQueued)
		})
		a.doneMessages[id] = at
		delete(a.queuedMessages, id)
	}

	err := a.persistStateLocked()
	if err == nil {
		return nil
	}

	// Every write holds all of memory, so a later one would record a finished turn whose reply never went out.
	for _, restore := range undo {
		restore()
	}
	for _, reply := range replies {
		delete(a.outbox, reply.ID)
	}
	return fmt.Errorf("failed to persist state: %w", err)
}

func restoreEntry[V any](entries map[string]V, key string, value V, existed bool) {
	if existed {
		entries[key] = value
		return
	}
	delete(entries, key)
}

// Restore loads a whole persisted snapshot and writes it back once.
func (a *AppState) Restore(jobs map[string]*JobData, queued map[string]*QueuedMessage, done map[string]time.Time, outbox map[string]*OutboxMessage) error {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	for jobID, jobData := range jobs {
		copied := *jobData
		copied.PullRequests = storedPullRequests(jobData.PullRequests)
		copied.Repos = copyOfRepos(jobData.Repos)
		a.jobs[jobID] = &copied
	}
	for msgID, queuedMsg := range queued {
		copied := *queuedMsg
		a.queuedMessages[msgID] = &copied
	}
	for msgID, doneAt := range done {
		a.doneMessages[msgID] = doneAt
	}
	for id, outboxMsg := range outbox {
		copied := *outboxMsg
		a.outbox[id] = &copied
	}

	if err := a.persistStateLocked(); err != nil {
		return fmt.Errorf("failed to persist state: %w", err)
	}

	return nil
}

func (a *AppState) IsMessageDone(processedMessageID string) bool {
	a.mutex.RLock()
	defer a.mutex.RUnlock()
	_, done := a.doneMessages[processedMessageID]
	return done
}

// CleanupDoneMessages forgets messages finished before cutoff and persists state
func (a *AppState) CleanupDoneMessages(cutoff time.Time) error {
	a.mutex.Lock()
	defer a.mutex.Unlock()

	removed := 0
	for msgID, doneAt := range a.doneMessages {
		if doneAt.Before(cutoff) {
			delete(a.doneMessages, msgID)
			removed++
		}
	}
	if removed == 0 {
		return nil
	}

	if err := a.persistStateLocked(); err != nil {
		return fmt.Errorf("failed to persist state: %w", err)
	}

	return nil
}

// GetWaitingStart gives the saved wait of a start, if it waits.
func (a *AppState) GetWaitingStart(processedMessageID string) (WaitingStart, bool) {
	a.mutex.RLock()
	defer a.mutex.RUnlock()
	start, waits := a.waitingStarts[processedMessageID]
	return start, waits
}

// TellWaitingStart saves that a start waits since since, unless it waits already, and that its thread is
// told. It says whether the thread was told before, and writes only when that changes. Waits that began before
// forgetBefore are forgotten.
func (a *AppState) TellWaitingStart(processedMessageID string, since, forgetBefore time.Time) (toldBefore bool, err error) {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	start, waits := a.waitingStarts[processedMessageID]
	if waits && start.Told {
		return true, nil
	}
	if !waits {
		start.Since = since
	}
	for id, other := range a.waitingStarts {
		if other.Since.Before(forgetBefore) {
			delete(a.waitingStarts, id)
		}
	}
	start.Told = true
	a.waitingStarts[processedMessageID] = start
	if err := a.persistStateLocked(); err != nil {
		return false, fmt.Errorf("failed to persist state: %w", err)
	}
	return false, nil
}

// ForgetWaitingStart forgets the wait of a start that runs or gave up.
func (a *AppState) ForgetWaitingStart(processedMessageID string) error {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	if _, waits := a.waitingStarts[processedMessageID]; !waits {
		return nil
	}
	delete(a.waitingStarts, processedMessageID)
	if err := a.persistStateLocked(); err != nil {
		return fmt.Errorf("failed to persist state: %w", err)
	}
	return nil
}

// RestoreEndedJobs puts back the ended jobs a state file held. The Restore that follows writes them.
func (a *AppState) RestoreEndedJobs(ended map[string]*JobData) {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	for jobID, job := range ended {
		copied := copyOfJob(job)
		a.endedJobs[jobID] = &copied
	}
}

// RestoreWaitingStarts puts back the waits a state file held. The Restore that follows writes them.
func (a *AppState) RestoreWaitingStarts(starts map[string]WaitingStart) {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	for id, start := range starts {
		a.waitingStarts[id] = start
	}
}

func (a *AppState) AddOutboxMessage(msg OutboxMessage) error {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	a.outbox[msg.ID] = &msg

	if err := a.persistStateLocked(); err != nil {
		return fmt.Errorf("failed to persist state: %w", err)
	}

	return nil
}

func (a *AppState) RemoveOutboxMessage(id string) error {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	if _, exists := a.outbox[id]; !exists {
		return nil
	}
	delete(a.outbox, id)

	if err := a.persistStateLocked(); err != nil {
		return fmt.Errorf("failed to persist state: %w", err)
	}

	return nil
}

// OutboxCount counts the replies not yet delivered.
func (a *AppState) OutboxCount() int {
	a.mutex.RLock()
	defer a.mutex.RUnlock()
	return len(a.outbox)
}

// GetAllOutboxMessages returns the unsent replies, oldest first
func (a *AppState) GetAllOutboxMessages() []OutboxMessage {
	a.mutex.RLock()
	defer a.mutex.RUnlock()
	result := make([]OutboxMessage, 0, len(a.outbox))
	for _, msg := range a.outbox {
		result = append(result, *msg)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].QueuedAt.Before(result[j].QueuedAt) })
	return result
}

// stateFileMode keeps the agent user out: the state holds the messages of every job.
const stateFileMode = 0600

// RestrictStateFiles takes other users' access from the state files older versions wrote in a config folder:
// those of every instance and set-aside ones too, as nothing may write those again.
func RestrictStateFiles(configDir string) {
	// Versions before v0.0.105 kept one state file in the config folder itself.
	folders := []string{configDir}
	instancesDir := filepath.Join(configDir, "instances")
	for _, instance := range listStateFolder(instancesDir) {
		if instance.IsDir() {
			folders = append(folders, filepath.Join(instancesDir, instance.Name()))
		}
	}
	for _, folder := range folders {
		for _, file := range listStateFolder(folder) {
			if !file.Type().IsRegular() || !strings.HasPrefix(file.Name(), "state.json") {
				continue
			}
			path := filepath.Join(folder, file.Name())
			if err := os.Chmod(path, stateFileMode); err != nil {
				log.Warn("⚠️ Other users may be able to read the state file %s: %v", path, err)
			}
		}
	}
}

func listStateFolder(folder string) []os.DirEntry {
	entries, err := os.ReadDir(folder)
	if err != nil && !os.IsNotExist(err) {
		log.Warn("⚠️ Other users may be able to read state files in %s, which can't be listed: %v", folder, err)
	}
	return entries
}

// persistStateLocked persists the current state to disk
// MUST be called with mutex already locked
func (a *AppState) persistStateLocked() error {
	if a.statePath == "" {
		return fmt.Errorf("state path not configured")
	}

	// Create the state object
	state := PersistedState{
		AgentID:        a.agentID,
		Jobs:           a.jobs,
		QueuedMessages: a.queuedMessages,
		DoneMessages:   a.doneMessages,
		Outbox:         a.outbox,
		WaitingStarts:  a.waitingStarts,
		EndedJobs:      a.endedJobs,
	}

	// Marshal to JSON with pretty printing
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal state: %w", err)
	}

	// Ensure directory exists
	dir := filepath.Dir(a.statePath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create state directory: %w", err)
	}

	// Write to temporary file first, synced so a host crash can't leave an empty file behind the rename
	tempPath := a.statePath + ".tmp"
	if err := writeFileSynced(tempPath, data, stateFileMode); err != nil {
		return fmt.Errorf("failed to write temp state file: %w", err)
	}

	// Atomic rename
	if err := os.Rename(tempPath, a.statePath); err != nil {
		return fmt.Errorf("failed to rename state file: %w", err)
	}
	if err := syncDir(dir); err != nil {
		log.Warn("⚠️ Failed to sync state directory %s: %v", dir, err)
	}
	if afterPersist != nil {
		afterPersist(a.statePath)
	}

	return nil
}

// afterPersist lets tests look at every state file written, each a point a crash could leave behind.
var afterPersist func(statePath string)

// SetAfterPersistForTest sets the hook for tests in other packages and returns a function that clears it.
func SetAfterPersistForTest(hook func(statePath string)) (restore func()) {
	afterPersist = hook
	return func() { afterPersist = nil }
}

func writeFileSynced(path string, data []byte, perm os.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	// A file already there, left by a crash, keeps its old mode when opened.
	err = file.Chmod(perm)
	if err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close())
}

// syncDir makes a rename survive a host crash.
func syncDir(dir string) error {
	// Windows can't fsync a directory.
	if runtime.GOOS == "windows" {
		return nil
	}
	handle, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(handle.Sync(), handle.Close())
}

// unreadableStateMarker sits between the state file's name and the time it was set aside.
const unreadableStateMarker = ".unreadable-"

// SetAsideUnreadableState renames a bad state file next to itself and returns the new path.
// CleanupHold reads the renamed file, so nothing but an operator may remove it.
func SetAsideUnreadableState(statePath string) (string, error) {
	asidePath := statePath + unreadableStateMarker + time.Now().UTC().Format("20060102T150405.000000000Z")
	if err := os.Rename(statePath, asidePath); err != nil {
		return "", err
	}
	// Safe to only warn: a rename lost to a crash leaves the bad file, and the next boot sets it aside again.
	if err := syncDir(filepath.Dir(statePath)); err != nil {
		log.Warn("⚠️ Failed to sync state directory after setting aside %s: %v", asidePath, err)
	}
	return asidePath, nil
}

// CleanupHold checks for set-aside unreadable state files before cleanup can delete forgotten work.
// Reading disk each time preserves the hold across restarts and lets an operator clear it.
func (a *AppState) CleanupHold() string {
	dir := filepath.Dir(a.statePath)
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		return fmt.Sprintf("can't check %s for a set-aside state file: %v", dir, err)
	}
	prefix := filepath.Base(a.statePath) + unreadableStateMarker
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			return fmt.Sprintf(
				"the state file was unreadable and was set aside as %s. To clear this, save what you need from the worktrees, then remove every %s* file in %s. Cleanup then deletes everything the state doesn't track",
				entry.Name(), prefix, dir,
			)
		}
	}
	return ""
}

// JobsHeldByOtherInstances is the IDs of the jobs in the state files of the other nairid instances of this
// config folder. An instance whose state can't be read or was set aside holds jobs nobody can name, so that
// is an error.
func (a *AppState) JobsHeldByOtherInstances() (map[string]bool, error) {
	ownDir := filepath.Dir(a.statePath)
	instancesDir := filepath.Dir(ownDir)
	stateName := filepath.Base(a.statePath)
	instances, err := os.ReadDir(instancesDir)
	if err != nil {
		return nil, fmt.Errorf("can't list the instances in %s: %w", instancesDir, err)
	}
	held := make(map[string]bool)
	for _, instance := range instances {
		if !instance.IsDir() || instance.Name() == filepath.Base(ownDir) {
			continue
		}
		jobIDs, err := jobIDsInState(filepath.Join(instancesDir, instance.Name()), stateName)
		if err != nil {
			return nil, fmt.Errorf("can't read the jobs of instance %s: %w", instance.Name(), err)
		}
		for _, jobID := range jobIDs {
			held[jobID] = true
		}
	}
	return held, nil
}

func jobIDsInState(instanceDir, stateName string) ([]string, error) {
	files, err := os.ReadDir(instanceDir)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if strings.HasPrefix(file.Name(), stateName+unreadableStateMarker) {
			return nil, fmt.Errorf("its state file was set aside as %s", file.Name())
		}
	}
	data, err := os.ReadFile(filepath.Join(instanceDir, stateName))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var state struct {
		Jobs map[string]json.RawMessage `json:"jobs"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, err
	}
	jobIDs := make([]string, 0, len(state.Jobs))
	for jobID := range state.Jobs {
		jobIDs = append(jobIDs, jobID)
	}
	return jobIDs, nil
}

// LoadState loads persisted state from disk
// Returns LoadedState containing the loaded data and a boolean indicating success, or an error
func LoadState(statePath string) (*LoadedState, error) {
	// Check if state file exists
	if _, err := os.Stat(statePath); os.IsNotExist(err) {
		return &LoadedState{
			AgentID:        "",
			Jobs:           nil,
			QueuedMessages: nil,
			Loaded:         false,
		}, nil
	}

	// Read the state file
	data, err := os.ReadFile(statePath)
	if err != nil {
		return nil, fmt.Errorf("failed to read state file: %w", err)
	}

	// Unmarshal the state
	var state PersistedState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("failed to unmarshal state: %w", err)
	}
	loadedAt := time.Now()
	for _, job := range state.Jobs {
		job.addWhatOlderVersionsDidNotSave(loadedAt)
	}

	return &LoadedState{
		AgentID:        state.AgentID,
		Jobs:           state.Jobs,
		QueuedMessages: state.QueuedMessages,
		SeenMessages:   state.SeenMessages,
		DoneMessages:   state.DoneMessages,
		Outbox:         state.Outbox,
		WaitingStarts:  state.WaitingStarts,
		EndedJobs:      state.EndedJobs,
		Loaded:         true,
	}, nil
}
