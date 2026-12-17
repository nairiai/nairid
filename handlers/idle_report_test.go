package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gammazero/workerpool"

	"nairid/core/log"
	"nairid/models"
)

// workInHand stands in for the turn registry, the dispatcher and the outbox.
type workInHand struct {
	mu                      sync.Mutex
	running, queued, outbox int
}

func (w *workInHand) set(running, queued, outbox int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running, w.queued, w.outbox = running, queued, outbox
}

func (w *workInHand) sources() IdleSources {
	read := func(n *int) func() int {
		return func() int {
			w.mu.Lock()
			defer w.mu.Unlock()
			return *n
		}
	}
	return IdleSources{RunningTurns: read(&w.running), QueuedMessages: read(&w.queued), Outbox: read(&w.outbox)}
}

var idleT0 = time.Date(2026, 1, 2, 15, 4, 5, 0, time.UTC)

func TestIdleReporter_FirstReadIsReported(t *testing.T) {
	work := &workInHand{}
	reporter := NewIdleReporter(work.sources())

	report, changed := reporter.observe(idleT0)
	if !changed || !report.Idle || report.IdleSince == nil || !report.IdleSince.Equal(idleT0) {
		t.Fatalf("first read = %+v changed=%v, want idle since t0 and changed", report, changed)
	}
	report, changed = reporter.observe(idleT0.Add(time.Minute))
	if changed || !report.IdleSince.Equal(idleT0) {
		t.Errorf("second idle read = %+v changed=%v, want unchanged and idle since t0", report, changed)
	}
}

func TestIdleReporter_AnyWorkInHandIsBusy(t *testing.T) {
	for _, tt := range []struct {
		name                    string
		running, queued, outbox int
	}{
		{"a running turn", 1, 1, 0},
		{"a message waiting for its turn", 0, 1, 0},
		{"a reply not yet delivered", 0, 0, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			work := &workInHand{}
			reporter := NewIdleReporter(work.sources())
			reporter.observe(idleT0)

			work.set(tt.running, tt.queued, tt.outbox)
			report, changed := reporter.observe(idleT0.Add(time.Second))
			want := IdleReport{RunningTurns: tt.running, QueuedMessages: tt.queued, Outbox: tt.outbox}
			if !changed || report != want {
				t.Errorf("got %+v changed=%v, want %+v changed", report, changed, want)
			}
		})
	}
}

func TestIdleReporter_IdleSinceIsWhenTheLastWorkEnded(t *testing.T) {
	work := &workInHand{}
	reporter := NewIdleReporter(work.sources())
	reporter.observe(idleT0)

	work.set(1, 1, 0)
	reporter.observe(idleT0.Add(time.Minute))
	work.set(2, 2, 0)
	if _, changed := reporter.observe(idleT0.Add(2 * time.Minute)); changed {
		t.Error("a second turn while busy is not a change")
	}
	work.set(0, 0, 1)
	if _, changed := reporter.observe(idleT0.Add(3 * time.Minute)); changed {
		t.Error("a reply still in the outbox keeps the agent busy")
	}

	work.set(0, 0, 0)
	ended := idleT0.Add(4 * time.Minute)
	report, changed := reporter.observe(ended)
	if !changed || !report.Idle || !report.IdleSince.Equal(ended) {
		t.Fatalf("got %+v changed=%v, want idle since the outbox emptied", report, changed)
	}
	if report, _ = reporter.observe(ended.Add(time.Hour)); !report.IdleSince.Equal(ended) {
		t.Errorf("idle_since moved to %v while nothing happened", report.IdleSince)
	}
}

func TestIdleReport_JSON(t *testing.T) {
	since := idleT0
	for _, tt := range []struct {
		report IdleReport
		want   string
	}{
		{IdleReport{Idle: true, IdleSince: &since},
			`{"idle":true,"idle_since":"2026-01-02T15:04:05Z","running_turns":0,"queued_messages":0,"outbox":0}`},
		{IdleReport{RunningTurns: 1, QueuedMessages: 2, Outbox: 3},
			`{"idle":false,"idle_since":null,"running_turns":1,"queued_messages":2,"outbox":3}`},
	} {
		got, err := json.Marshal(tt.report)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tt.want {
			t.Errorf("got %s, want %s", got, tt.want)
		}
	}
}

func idleReports(t *testing.T, ws *mockWS) []IdleReport {
	t.Helper()
	var reports []IdleReport
	for _, call := range ws.getCalls() {
		if call.Event != IdleReportEvent || len(call.Args) != 1 {
			t.Fatalf("emitted %s with %d args", call.Event, len(call.Args))
		}
		reports = append(reports, call.Args[0].(IdleReport))
	}
	return reports
}

func TestIdleReporter_SendsChangesAndResendsOnly(t *testing.T) {
	work := &workInHand{}
	reporter := NewIdleReporter(work.sources())
	reporter.step(idleT0) // read before any connection: nothing to send on
	ws := &mockWS{}

	reporter.Connected(ws)
	reporter.step(idleT0.Add(time.Second))
	reporter.step(idleT0.Add(2 * time.Second))
	if reports := idleReports(t, ws); len(reports) != 1 || !reports[0].Idle {
		t.Fatalf("a connect sends the state once, got %+v", reports)
	}

	work.set(1, 1, 0)
	reporter.step(idleT0.Add(3 * time.Second))
	reporter.Resend()
	reporter.step(idleT0.Add(4 * time.Second))
	reports := idleReports(t, ws)
	if len(reports) != 3 || reports[1].Idle || reports[2] != reports[1] {
		t.Fatalf("want the busy change and one resend of it, got %+v", reports)
	}

	reporter.Disconnected(&mockWS{}) // a late close of some older socket
	reporter.Disconnected(ws)
	work.set(0, 0, 0)
	reporter.step(idleT0.Add(5 * time.Second))
	if got := len(idleReports(t, ws)); got != 3 {
		t.Fatalf("sent %d reports, a change while disconnected must not go out", got)
	}

	next := &mockWS{}
	reporter.Connected(next)
	reporter.step(idleT0.Add(6 * time.Second))
	reports = idleReports(t, next)
	if len(reports) != 1 || !reports[0].Idle || !reports[0].IdleSince.Equal(idleT0.Add(5*time.Second)) {
		t.Errorf("the new connection must get the idle state as it changed while away, got %+v", reports)
	}
}

func TestIdleReporter_LogsEachChangeOnce(t *testing.T) {
	var logged bytes.Buffer
	log.SetWriterWithLevel(&logged, slog.LevelInfo)
	t.Cleanup(func() { log.SetWriterWithLevel(os.Stdout, slog.Level(1000)) })
	work := &workInHand{}
	reporter := NewIdleReporter(work.sources())
	reporter.Connected(&mockWS{})

	reporter.step(idleT0)
	reporter.Resend()
	reporter.step(idleT0.Add(time.Second))
	work.set(1, 1, 0)
	reporter.step(idleT0.Add(2 * time.Second))
	reporter.Resend()
	reporter.step(idleT0.Add(3 * time.Second))
	work.set(0, 0, 0)
	reporter.step(idleT0.Add(4 * time.Second))

	out := logged.String()
	if got := strings.Count(out, "💤 Agent is now idle"); got != 2 {
		t.Errorf("logged idle %d times, want 2:\n%s", got, out)
	}
	if got := strings.Count(out, "🏃 Agent is now busy: 1 running turns, 1 queued messages, 0 in outbox"); got != 1 {
		t.Errorf("logged busy %d times, want 1:\n%s", got, out)
	}
}

func takeKick(t *testing.T, reporter *IdleReporter, what string) {
	t.Helper()
	select {
	case <-reporter.kick:
	default:
		t.Fatalf("%s must wake the reporter", what)
	}
}

func TestIdleReporter_FollowsRunningTurns(t *testing.T) {
	f := newStopFixture(t)
	none := func() int { return 0 }
	reporter := NewIdleReporter(IdleSources{RunningTurns: f.handler.RunningTurns, QueuedMessages: none, Outbox: none})
	f.handler.SetIdleReporter(reporter)
	reporter.observe(idleT0)

	f.handler.runTurn("j1", "cmsg_1", func(ctx context.Context) error {
		takeKick(t, reporter, "beginning a turn")
		if report, changed := reporter.observe(idleT0.Add(time.Second)); !changed || report.RunningTurns != 1 {
			t.Errorf("got %+v changed=%v, want busy with one running turn", report, changed)
		}
		return errLeftForPoller
	})

	takeKick(t, reporter, "ending a turn")
	if report, changed := reporter.observe(idleT0.Add(2 * time.Second)); !changed || !report.Idle {
		t.Errorf("got %+v changed=%v, want idle once the turn ended", report, changed)
	}
}

// A message is counted from the moment the dispatcher takes it until it finishes, and each step wakes the reporter.
func TestIdleReporter_FollowsTheDispatcher(t *testing.T) {
	appState := models.NewAppState("agent", filepath.Join(t.TempDir(), "state.json"))
	// One worker, already busy: the job's message waits in its channel.
	pool := workerpool.New(1)
	busy := make(chan struct{})
	pool.Submit(func() { <-busy })
	dispatcher := NewJobDispatcher(&MessageHandler{}, pool, appState)
	// The job's processor logs, so it must be gone before the next test swaps the logger.
	t.Cleanup(func() {
		dispatcher.EvictJob("j1")
		close(busy)
		pool.StopWait()
	})
	reporter := NewIdleReporter(IdleSources{
		RunningTurns:   func() int { return 0 },
		QueuedMessages: dispatcher.PendingMessages,
		Outbox:         appState.OutboxCount,
	})
	dispatcher.SetIdleReporter(reporter)
	reporter.observe(idleT0)

	dispatcher.Dispatch(replyMessage("1"))
	takeKick(t, reporter, "accepting a message")
	if report, changed := reporter.observe(idleT0.Add(time.Second)); !changed || report.QueuedMessages != 1 {
		t.Fatalf("got %+v changed=%v, want busy with one queued message", report, changed)
	}

	dispatcher.DropQueuedMessages("j1")
	takeKick(t, reporter, "finishing a message")
	if report, changed := reporter.observe(idleT0.Add(2 * time.Second)); !changed || !report.Idle {
		t.Errorf("got %+v changed=%v, want idle once the message is finished", report, changed)
	}
}

// A reply makes the agent busy until the backend has it, and the running reporter sends both changes.
func TestIdleReporter_FollowsTheOutbox(t *testing.T) {
	appState := models.NewAppState("agent", filepath.Join(t.TempDir(), "state.json"))
	reporter := NewIdleReporter(IdleSources{
		RunningTurns:   func() int { return 0 },
		QueuedMessages: func() int { return 0 },
		Outbox:         appState.OutboxCount,
	})
	ws := &mockWS{}
	reporter.Connected(ws)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	reporter.Start(ctx)
	waitUntil(t, func() bool { return len(ws.getCalls()) == 1 })

	sender := newMessageSenderForTest(NewConnectionState(), &mockHTTP{}, &mockWS{})
	sender.SetOutbox(appState)
	sender.SetIdleReporter(reporter)
	// Nothing sends yet, so the reply stays in the outbox.
	sender.QueueMessage("cc_message", makeTestMessage(models.MessageTypeAssistantMessage).Data)
	waitUntil(t, func() bool { return len(ws.getCalls()) == 2 })

	stopped := make(chan struct{})
	go func() {
		sender.processQueue()
		close(stopped)
	}()
	t.Cleanup(func() {
		sender.Close()
		<-stopped
	})
	waitUntil(t, func() bool { return len(ws.getCalls()) == 3 })

	reports := idleReports(t, ws)
	if !reports[0].Idle || reports[1].Idle || reports[1].Outbox != 1 || !reports[2].Idle {
		t.Errorf("want idle, busy with one reply in the outbox, idle; got %+v", reports)
	}
}
