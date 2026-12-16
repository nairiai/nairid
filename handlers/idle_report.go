package handlers

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"nairid/core/log"
)

// IdleReportEvent tells the backend whether the agent is idle: no turn running, no message in the
// dispatcher and an empty outbox, so every reply has reached the backend. nairid sends it when the
// agent goes idle or busy, after each ping and right after each connect. The payload is IdleReport:
//
//	{"idle": true, "idle_since": "2026-01-02T15:04:05Z", "running_turns": 0, "queued_messages": 0, "outbox": 0}
//
// idle_since is null while busy. queued_messages counts the messages the dispatcher took and has not
// finished, the one whose turn runs included. A backend with no listener for the event drops it.
const IdleReportEvent = "idle_report_v1"

// IdleReport is the payload of IdleReportEvent.
type IdleReport struct {
	Idle           bool       `json:"idle"`
	IdleSince      *time.Time `json:"idle_since"`
	RunningTurns   int        `json:"running_turns"`
	QueuedMessages int        `json:"queued_messages"`
	Outbox         int        `json:"outbox"`
}

// IdleSources count the work the agent has in hand.
type IdleSources struct {
	RunningTurns   func() int
	QueuedMessages func() int
	Outbox         func() int
}

// IdleReporter tells the backend when the agent goes idle or busy. Only its goroutine reads the
// counts and sends, so reports go out in the order the states were seen.
type IdleReporter struct {
	sources IdleSources
	kick    chan struct{}
	resend  atomic.Bool

	socketMu sync.Mutex
	socket   wsEmitter

	// Read and written by the reporter's goroutine only.
	known     bool
	idle      bool
	idleSince time.Time // when idle last changed
}

func NewIdleReporter(sources IdleSources) *IdleReporter {
	return &IdleReporter{sources: sources, kick: make(chan struct{}, 1)}
}

// Start reads the state now and after every Changed, until ctx ends.
func (r *IdleReporter) Start(ctx context.Context) {
	r.Changed()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-r.kick:
				r.step(time.Now())
			}
		}
	}()
}

// Changed asks for the counts to be read again. It never blocks, so callers may hold their own locks.
// A state that flips and flips back before the read is not reported.
func (r *IdleReporter) Changed() {
	if r == nil {
		return
	}
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// Resend sends the current state even if it has not changed.
func (r *IdleReporter) Resend() {
	if r == nil {
		return
	}
	r.resend.Store(true)
	r.Changed()
}

// Connected sends the current state on a new connection, and later reports too.
func (r *IdleReporter) Connected(socket wsEmitter) {
	if r == nil {
		return
	}
	r.socketMu.Lock()
	r.socket = socket
	r.socketMu.Unlock()
	r.Resend()
}

// Disconnected holds reports until the next connection. A late close of an older socket keeps the newer one.
func (r *IdleReporter) Disconnected(socket wsEmitter) {
	if r == nil {
		return
	}
	r.socketMu.Lock()
	defer r.socketMu.Unlock()
	if r.socket == socket {
		r.socket = nil
	}
}

func (r *IdleReporter) step(now time.Time) {
	resend := r.resend.Swap(false)
	report, changed := r.observe(now)
	if changed || resend {
		r.send(report)
	}
}

// observe reads the counts and says whether the agent went idle or busy since the last read.
func (r *IdleReporter) observe(now time.Time) (IdleReport, bool) {
	report := IdleReport{
		RunningTurns:   r.sources.RunningTurns(),
		QueuedMessages: r.sources.QueuedMessages(),
		Outbox:         r.sources.Outbox(),
	}
	report.Idle = report.RunningTurns == 0 && report.QueuedMessages == 0 && report.Outbox == 0
	changed := !r.known || report.Idle != r.idle
	r.known = true
	r.idle = report.Idle
	if changed {
		r.idleSince = now.UTC()
		logIdleTransition(report)
	}
	if report.Idle {
		since := r.idleSince
		report.IdleSince = &since
	}
	return report, changed
}

func logIdleTransition(report IdleReport) {
	if report.Idle {
		log.Info("💤 Agent is now idle: no running turns, no queued messages, empty outbox")
		return
	}
	log.Info("🏃 Agent is now busy: %d running turns, %d queued messages, %d in outbox",
		report.RunningTurns, report.QueuedMessages, report.Outbox)
}

// send skips a report while disconnected: the next connection gets the state then.
func (r *IdleReporter) send(report IdleReport) {
	r.socketMu.Lock()
	socket := r.socket
	r.socketMu.Unlock()
	if socket == nil {
		return
	}
	if err := socket.Emit(IdleReportEvent, report); err != nil {
		log.Warn("⚠️ Failed to send the idle report: %v", err)
	}
}
