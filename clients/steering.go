package clients

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// ErrSteeringClosed: the run takes no more messages, so the message waits for its own turn.
var ErrSteeringClosed = errors.New("the running turn takes no more messages")

// CodexSteeredLine is the type of the output line that marks where Codex read a message sent during its turn.
const CodexSteeredLine = "nairid.steered"

// Steering carries messages into the CLI run of one turn. The turn's handler makes it, and a client whose CLI
// can take messages while it works opens it. If no client does, every message waits as before.
type Steering struct {
	ctx        context.Context
	close      context.CancelFunc
	opened     chan struct{}
	onConsumed func(id string)

	mu       sync.Mutex
	deliver  func(id, prompt string) error
	consumed []string
	readAt   []time.Time // of each of consumed
}

// NewSteering returns a Steering that closes with ctx. onConsumed is called once for each message the CLI reads.
func NewSteering(ctx context.Context, onConsumed func(id string)) *Steering {
	ctx, cancel := context.WithCancel(ctx)
	return &Steering{ctx: ctx, close: cancel, opened: make(chan struct{}), onConsumed: onConsumed}
}

// Open lets messages in through deliver, which must not wait for the CLI to act on them.
func (s *Steering) Open(deliver func(id, prompt string) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deliver != nil {
		return
	}
	s.deliver = deliver
	close(s.opened)
}

// Close keeps further messages out. The CLI may still read one that was delivered before.
func (s *Steering) Close() { s.close() }

func (s *Steering) Opened() <-chan struct{} { return s.opened }

// Context ends when the run takes no more messages.
func (s *Steering) Context() context.Context { return s.ctx }

// Deliver hands a message to the CLI. It counts as part of the turn only once the CLI has read it.
func (s *Steering) Deliver(id, prompt string) error {
	s.mu.Lock()
	deliver := s.deliver
	s.mu.Unlock()
	if deliver == nil || s.ctx.Err() != nil {
		return ErrSteeringClosed
	}
	return deliver(id, prompt)
}

// MarkConsumed records that the CLI has read the message.
func (s *Steering) MarkConsumed(id string) {
	s.mu.Lock()
	if slices.Contains(s.consumed, id) {
		s.mu.Unlock()
		return
	}
	s.consumed = append(s.consumed, id)
	s.readAt = append(s.readAt, time.Now())
	s.mu.Unlock()
	if s.onConsumed != nil {
		s.onConsumed(id)
	}
}

// ConsumedIDs is the messages the CLI has read, in that order.
func (s *Steering) ConsumedIDs() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.consumed)
}

// ConsumedMsAgo is the messages the CLI has read, and how many milliseconds ago it read each.
func (s *Steering) ConsumedMsAgo() (ids []string, msAgo []int64) {
	if s == nil {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, at := range s.readAt {
		msAgo = append(msAgo, time.Since(at).Milliseconds())
	}
	return slices.Clone(s.consumed), msAgo
}

type steeringKey struct{}

// WithSteering offers steering to the coding tool started with ctx.
func WithSteering(ctx context.Context, steering *Steering) context.Context {
	return context.WithValue(ctx, steeringKey{}, steering)
}

// SteeringFrom returns the turn's steering, or nil when its messages wait.
func SteeringFrom(ctx context.Context) *Steering {
	steering, _ := ctx.Value(steeringKey{}).(*Steering)
	return steering
}

// PartlyAnswered is a run that failed after it had answered some of its messages.
type PartlyAnswered struct {
	Output   string // the run's lines up to its last complete answer
	Answered []int  // as in core.ErrPartlyAnswered
	Err      error
}

func (e *PartlyAnswered) Error() string { return e.Err.Error() }
func (e *PartlyAnswered) Unwrap() error { return e.Err }
