// Package wake tells when the machine nairid runs on wakes from a pause, such as a VM restored from a
// memory snapshot or a laptop out of sleep.
package wake

import (
	"context"
	"time"
)

// Clock reads the wall clock and the monotonic clock at the same moment. Tests stand in for SystemClock.
type Clock func() (wall time.Time, mono time.Duration)

var monoStart = time.Now()

// SystemClock reads the machine's clocks; mono counts from when nairid started.
func SystemClock() (time.Time, time.Duration) {
	now := time.Now()
	return now.Round(0), now.Sub(monoStart)
}

// Detector sees a wake as one check interval overrunning on either clock. Hypervisors differ in which
// clock a pause moves: some freeze the monotonic clock and set the wall clock on restore, others advance
// both. A process stopped (SIGSTOP) or starved of CPU for longer than the threshold also counts, which is
// fine: its connection is likely dead too.
type Detector struct {
	clock     Clock
	interval  time.Duration
	threshold time.Duration
	lastWall  time.Time
	lastMono  time.Duration
}

// NewDetector checks every interval and reports overruns of more than threshold, which must stay above
// NTP slews and scheduling delays.
func NewDetector(clock Clock, interval, threshold time.Duration) *Detector {
	d := &Detector{clock: clock, interval: interval, threshold: threshold}
	d.mark()
	return d
}

func (d *Detector) mark() {
	d.lastWall, d.lastMono = d.clock()
}

// check returns how long the last check interval took, by the clock that moved further, and whether
// that is a wake. A backward wall clock jump leaves the monotonic reading to decide.
func (d *Detector) check() (time.Duration, bool) {
	wall, mono := d.clock()
	elapsed := max(wall.Sub(d.lastWall), mono-d.lastMono)
	d.lastWall, d.lastMono = wall, mono
	return elapsed, elapsed-d.interval > d.threshold
}

// Watch checks the clocks every interval, counting from NewDetector, until ctx ends. It calls onWake
// with how long the check that spanned the pause took.
func (d *Detector) Watch(ctx context.Context, onWake func(elapsed time.Duration)) {
	ticker := time.NewTicker(d.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if elapsed, woke := d.check(); woke {
			onWake(elapsed)
			// A slow onWake must not read as the next overrun.
			d.mark()
		}
	}
}
