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
}

type turnRegistry struct {
	mu               sync.Mutex
	turns            map[string]*runningTurn
	seenStopRequests map[string]string    // job id → requested_at already handled
	released         map[string]bool      // jobs to forget once their running turn ends
	releasedAt       map[string]time.Time // job id → when its released stop landed, kept releasedJobMemory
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

func (r *turnRegistry) Begin(jobID string) *runningTurn {
	ctx, cancel := context.WithCancel(context.Background())
	turn := &runningTurn{ctx: ctx, cancel: cancel}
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

func (r *turnRegistry) AnyRunning() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.turns) > 0
}

func (r *turnRegistry) Count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.turns)
}

func (r *turnRegistry) IsRunning(jobID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, running := r.turns[jobID]
	return running
}

func (r *turnRegistry) End(jobID string, turn *runningTurn) (stopped bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stopped = turn.ctx.Err() != nil
	turn.cancel()
	if r.turns[jobID] == turn {
		delete(r.turns, jobID)
	}
	return stopped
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
