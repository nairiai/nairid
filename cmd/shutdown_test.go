package main

import (
	"context"
	"sync"
	"testing"
	"time"
)

// fakeTurns has running turns until end is called.
type fakeTurns struct {
	mu      sync.Mutex
	running int
	ended   chan struct{}
}

func newFakeTurns(running int) *fakeTurns {
	return &fakeTurns{running: running, ended: make(chan struct{})}
}

func (f *fakeTurns) RunningTurns() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.running
}

func (f *fakeTurns) WaitForTurns(ctx context.Context) bool {
	select {
	case <-f.ended:
		return true
	case <-ctx.Done():
		return false
	}
}

func (f *fakeTurns) end() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running = 0
	close(f.ended)
}

// agentStops records the calls to stop the agent CLIs; each ends the turns, as their CLIs dying does.
type agentStops struct {
	mu     sync.Mutex
	turns  *fakeTurns
	graces []time.Duration
	at     time.Time
}

func (a *agentStops) stop(grace time.Duration) (terminated, killed int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.graces = append(a.graces, grace)
	a.at = time.Now()
	a.turns.end()
	return 1, 0
}

func (a *agentStops) calls() ([]time.Duration, time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]time.Duration(nil), a.graces...), a.at
}

func shortShutdownWaits(t *testing.T) {
	t.Helper()
	grace, settle, flush := agentStopGrace, stoppedTurnsSettle, outboxFlushTimeout
	agentStopGrace, stoppedTurnsSettle, outboxFlushTimeout = 50*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { agentStopGrace, stoppedTurnsSettle, outboxFlushTimeout = grace, settle, flush })
}

func runShutdown(turns *fakeTurns, stops *agentStops, drain time.Duration, hurry context.Context) (flushes int) {
	shutdown{
		turns:      turns,
		stopAgents: stops.stop,
		flush:      func(time.Duration) int { flushes++; return 0 },
		drain:      drain,
		hurry:      hurry,
	}.run()
	return flushes
}

func TestShutdown_TurnsThatEndInTimeLeaveTheAgentCLIsAlone(t *testing.T) {
	shortShutdownWaits(t)
	turns := newFakeTurns(2)
	stops := &agentStops{turns: turns}
	time.AfterFunc(50*time.Millisecond, turns.end)

	started := time.Now()
	flushes := runShutdown(turns, stops, 30*time.Second, context.Background())
	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("shutdown took %s although the turns ended after 50ms", took)
	}
	if graces, _ := stops.calls(); len(graces) != 0 {
		t.Errorf("stopped the agent CLIs %d times, want none", len(graces))
	}
	if flushes != 1 {
		t.Errorf("flushed the outbox %d times, want 1", flushes)
	}
}

func TestShutdown_StopsTheAgentCLIsWhenTheDrainTimesOut(t *testing.T) {
	shortShutdownWaits(t)
	turns := newFakeTurns(1)
	stops := &agentStops{turns: turns}
	drain := 200 * time.Millisecond

	started := time.Now()
	flushes := runShutdown(turns, stops, drain, context.Background())
	graces, stoppedAt := stops.calls()
	if len(graces) != 1 || graces[0] != agentStopGrace {
		t.Fatalf("stopped the agent CLIs with %v, want once with %s", graces, agentStopGrace)
	}
	if waited := stoppedAt.Sub(started); waited < drain {
		t.Errorf("stopped the agent CLIs after %s, before the %s drain ended", waited, drain)
	}
	if flushes != 1 {
		t.Errorf("flushed the outbox %d times, want 1", flushes)
	}
}

func TestShutdown_ASecondSignalCutsTheDrainShort(t *testing.T) {
	shortShutdownWaits(t)
	turns := newFakeTurns(1)
	stops := &agentStops{turns: turns}
	hurry, secondSignal := context.WithCancel(context.Background())
	defer secondSignal()
	time.AfterFunc(50*time.Millisecond, secondSignal)

	started := time.Now()
	runShutdown(turns, stops, 30*time.Second, hurry)
	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("shutdown took %s after a second signal", took)
	}
	if graces, _ := stops.calls(); len(graces) != 1 {
		t.Errorf("stopped the agent CLIs %d times, want 1", len(graces))
	}
}

func TestShutdownDrain_ReadsItsVariable(t *testing.T) {
	cases := map[string]time.Duration{
		"":      defaultShutdownDrain,
		"5000":  5 * time.Second,
		"0":     0,
		"soon":  defaultShutdownDrain,
		"-1000": defaultShutdownDrain,
	}
	for raw, want := range cases {
		got := shutdownDrain(func(key string) string {
			if key != shutdownDrainVariable {
				t.Errorf("read %s, want %s", key, shutdownDrainVariable)
			}
			return raw
		})
		if got != want {
			t.Errorf("%s=%q gave %s, want %s", shutdownDrainVariable, raw, got, want)
		}
	}
}
