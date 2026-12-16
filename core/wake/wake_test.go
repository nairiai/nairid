package wake

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	interval  = time.Second
	threshold = 5 * time.Second
)

type fakeClock struct {
	mu   sync.Mutex
	wall time.Time
	mono time.Duration
}

func newFakeClock() *fakeClock {
	return &fakeClock{wall: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) read() (time.Time, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wall, c.mono
}

func (c *fakeClock) advance(wall, mono time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wall = c.wall.Add(wall)
	c.mono += mono
}

func TestCheck(t *testing.T) {
	tests := []struct {
		name        string
		wall, mono  time.Duration
		wantElapsed time.Duration
		wantWake    bool
	}{
		{name: "normal tick", wall: time.Second, mono: time.Second, wantElapsed: time.Second},
		{
			name: "pause that advanced both clocks", wall: 60400 * time.Millisecond, mono: 60400 * time.Millisecond,
			wantElapsed: 60400 * time.Millisecond, wantWake: true,
		},
		{
			name: "pause that froze the monotonic clock and set the wall clock", wall: time.Hour + time.Second,
			mono: time.Second, wantElapsed: time.Hour + time.Second, wantWake: true,
		},
		{
			name: "overrun just past the threshold", wall: 6100 * time.Millisecond, mono: 6100 * time.Millisecond,
			wantElapsed: 6100 * time.Millisecond, wantWake: true,
		},
		{
			name: "process stopped for 10m and continued", wall: 10 * time.Minute, mono: 10 * time.Minute,
			wantElapsed: 10 * time.Minute, wantWake: true,
		},
		{name: "wall clock set back an hour", wall: -time.Hour, mono: time.Second, wantElapsed: time.Second},
		{
			name: "NTP slew", wall: time.Second + 500*time.Microsecond, mono: time.Second,
			wantElapsed: time.Second + 500*time.Microsecond,
		},
		{
			name: "short freeze under the threshold", wall: 5 * time.Second, mono: 5 * time.Second,
			wantElapsed: 5 * time.Second,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock := newFakeClock()
			d := NewDetector(clock.read, interval, threshold)

			clock.advance(tt.wall, tt.mono)
			elapsed, woke := d.check()

			if woke != tt.wantWake || elapsed != tt.wantElapsed {
				t.Errorf("check() = %s, %v; want %s, %v", elapsed, woke, tt.wantElapsed, tt.wantWake)
			}
		})
	}
}

func TestCheckReportsAWakeOnce(t *testing.T) {
	clock := newFakeClock()
	d := NewDetector(clock.read, interval, threshold)

	clock.advance(time.Hour, time.Second)
	if _, woke := d.check(); !woke {
		t.Fatal("missed the wake")
	}
	for i := range 3 {
		clock.advance(time.Second, time.Second)
		if elapsed, woke := d.check(); woke {
			t.Fatalf("tick %d after the wake reported another wake of %s", i+1, elapsed)
		}
	}
}

func startWatch(t *testing.T, d *Detector, onWake func(time.Duration)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		d.Watch(ctx, onWake)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Watch kept running after ctx ended")
		}
	})
}

func TestWatchCallsOnWake(t *testing.T) {
	clock := newFakeClock()
	gaps := make(chan time.Duration, 10)
	startWatch(t, NewDetector(clock.read, time.Millisecond, threshold), func(elapsed time.Duration) { gaps <- elapsed })

	clock.advance(time.Hour, 0)
	select {
	case elapsed := <-gaps:
		if elapsed != time.Hour {
			t.Errorf("onWake got %s, want 1h", elapsed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Watch never called onWake")
	}

	time.Sleep(50 * time.Millisecond)
	if len(gaps) != 0 {
		t.Errorf("onWake called %d more time(s) for one wake", len(gaps))
	}
}

// The refreshes onWake runs can take a while; that time must not count as the next overrun.
func TestWatchDoesNotCountASlowOnWake(t *testing.T) {
	clock := newFakeClock()
	gaps := make(chan time.Duration, 10)
	startWatch(t, NewDetector(clock.read, time.Millisecond, threshold), func(elapsed time.Duration) {
		clock.advance(time.Minute, time.Minute)
		gaps <- elapsed
	})

	clock.advance(time.Hour, 0)
	select {
	case <-gaps:
	case <-time.After(5 * time.Second):
		t.Fatal("Watch never called onWake")
	}

	time.Sleep(50 * time.Millisecond)
	if len(gaps) != 0 {
		t.Errorf("the slow onWake read as %d more wake(s)", len(gaps))
	}
}

// A wall reading that kept the monotonic one would hide a pause that only set the wall clock.
func TestSystemClockReadsTheWallClockApart(t *testing.T) {
	wall, mono := SystemClock()
	if strings.Contains(wall.String(), "m=") {
		t.Fatalf("wall reading %s carries a monotonic reading", wall)
	}

	time.Sleep(20 * time.Millisecond)
	laterWall, laterMono := SystemClock()
	if gap := laterWall.Sub(wall) - (laterMono - mono); gap > time.Second || gap < -time.Second {
		t.Errorf("clocks drifted %s apart in 20ms", gap)
	}
}
