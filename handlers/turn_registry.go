package handlers

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// releasedJobMemory outlives a job poll (60s client timeout) sent before a released stop landed.
const releasedJobMemory = 10 * time.Minute

type runningTurn struct {
	ctx           context.Context
	cancel        context.CancelFunc
	toldAboutWork atomic.Bool
	slackTools    atomic.Bool // the agent answers with the Slack tools
	feed          *turnFeed   // nil when messages wait for the turn to end
}

type turnRegistry struct {
	mu               sync.Mutex
	turns            map[string]*runningTurn
	seenStopRequests map[string]string    // job id → requested_at already handled
	released         map[string]bool      // jobs to forget once their running turn ends
	releasedAt       map[string]time.Time // job id → when its released stop landed, kept releasedJobMemory
	// Turns between enter and leave, and a channel closed when that count drops to zero.
	active int
	idle   chan struct{}
}

func newTurnRegistry() *turnRegistry {
	return &turnRegistry{
		turns:            map[string]*runningTurn{},
		seenStopRequests: map[string]string{},
		released:         map[string]bool{},
		releasedAt:       map[string]time.Time{},
	}
}

// markReleased records when the backend gave the job to another agent.
func (r *turnRegistry) markReleased(jobID string) {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, at := range r.releasedAt {
		if now.Sub(at) > releasedJobMemory {
			delete(r.releasedAt, id)
		}
	}
	r.releasedAt[jobID] = now
}

// releasedSince: a job poll sent at sentAt or earlier may list the job as it was before the switch.
func (r *turnRegistry) releasedSince(jobID string, sentAt time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	at, released := r.releasedAt[jobID]
	return released && !at.Before(sentAt)
}

// releaseAfterTurn marks a running job to be forgotten when its turn ends; false when no turn runs.
func (r *turnRegistry) releaseAfterTurn(jobID string) (running bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, running = r.turns[jobID]; running {
		r.released[jobID] = true
	}
	return running
}

func (r *turnRegistry) isReleased(jobID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.released[jobID]
}

func (r *turnRegistry) takeReleased(jobID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	released := r.released[jobID]
	delete(r.released, jobID)
	return released
}

// enter counts a turn from before its handler runs until runTurn returns, so a shutdown waits for the whole
// turn, its ack included. It refuses once nairid is shutting down; the flag is read under mu, so a drain that
// sets it and then reads the count never misses a turn.
func (r *turnRegistry) enter() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if IsShuttingDown() {
		return false
	}
	if r.active == 0 {
		r.idle = make(chan struct{})
	}
	r.active++
	return true
}

func (r *turnRegistry) leave() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.active--
	if r.active == 0 {
		close(r.idle)
	}
}

func (r *turnRegistry) activeTurns() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active
}

// waitIdle reports whether every entered turn returned before ctx ended.
func (r *turnRegistry) waitIdle(ctx context.Context) bool {
	r.mu.Lock()
	if r.active == 0 {
		r.mu.Unlock()
		return true
	}
	idle := r.idle
	r.mu.Unlock()
	select {
	case <-idle:
		return true
	case <-ctx.Done():
		return false
	}
}

func (r *turnRegistry) Begin(jobID string) *runningTurn {
	return r.beginFed(jobID, nil)
}

// beginFed is Begin for a turn that messages may join through the feed newFeed makes. A nil newFeed makes none.
func (r *turnRegistry) beginFed(jobID string, newFeed func(ctx context.Context) *turnFeed) *runningTurn {
	ctx, cancel := context.WithCancel(context.Background())
	turn := &runningTurn{ctx: ctx, cancel: cancel}
	if newFeed != nil {
		turn.feed = newFeed(ctx)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.turns[jobID] = turn
	return turn
}

func (r *turnRegistry) Stop(jobID string) (running bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	turn, exists := r.turns[jobID]
	if exists {
		turn.cancel()
	}
	return exists
}

// noteToldAboutWork marks the job's running turn, if there is one, as having told its thread a line about the work.
func (r *turnRegistry) noteToldAboutWork(jobID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if turn, running := r.turns[jobID]; running {
		turn.toldAboutWork.Store(true)
	}
}

// steeredIDs is the messages that joined the job's running turn.
func (r *turnRegistry) useSlackTools(jobID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if turn, running := r.turns[jobID]; running {
		turn.slackTools.Store(true)
	}
}

func (r *turnRegistry) usesSlackTools(jobID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	turn, running := r.turns[jobID]
	return running && turn.slackTools.Load()
}

func (r *turnRegistry) steeredIDs(jobID string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	turn, running := r.turns[jobID]
	if !running {
		return nil
	}
	return turn.feed.consumedIDs()
}

// steeredMsAgo is steeredIDs, and how many milliseconds ago the agent read each.
func (r *turnRegistry) steeredMsAgo(jobID string) (ids []string, msAgo []int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	turn, running := r.turns[jobID]
	if !running {
		return nil, nil
	}
	return turn.feed.consumedMsAgo()
}

// runningJobs lists first, unless it is "", and then the jobs with a running turn.
func (r *turnRegistry) runningJobs(first string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	jobs := make([]string, 0, len(r.turns)+1)
	if first != "" {
		jobs = append(jobs, first)
	}
	for jobID := range r.turns {
		if jobID != first {
			jobs = append(jobs, jobID)
		}
	}
	return jobs
}

func (r *turnRegistry) AnyRunning() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.turns) > 0
}

func (r *turnRegistry) IsRunning(jobID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, running := r.turns[jobID]
	return running
}

// End also gives back what the CLI had not read, under the lock, so a stop finds each message either in the turn or
// among the waiting ones. unread is what the CLI had not read when a stop came.
func (r *turnRegistry) End(jobID string, turn *runningTurn) (stopped bool, unread []takenMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stopped = turn.ctx.Err() != nil
	unread = turn.feed.endUnread(stopped)
	turn.cancel()
	if r.turns[jobID] == turn {
		delete(r.turns, jobID)
	}
	return stopped, unread
}

// The same request can arrive over the socket and again from the job poll.
func (r *turnRegistry) claimStopRequest(jobID, requestedAt string) (first bool) {
	if requestedAt == "" {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seenStopRequests[jobID] == requestedAt {
		return false
	}
	r.seenStopRequests[jobID] = requestedAt
	return true
}
