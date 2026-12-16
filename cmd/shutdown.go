package main

import (
	"context"
	"strconv"
	"time"

	"nairid/clients"
	"nairid/core/log"
	"nairid/handlers"
)

const (
	// shutdownDrainVariable is how many milliseconds a shutdown waits for running turns before it stops
	// their agent CLIs.
	shutdownDrainVariable = "NAIRI_SHUTDOWN_DRAIN_MS"
	defaultShutdownDrain  = 25 * time.Second
)

// With the default drain these keep a shutdown under the ~30s a sandbox gives after SIGTERM. Vars so tests
// can shorten them.
var (
	agentStopGrace     = 2 * time.Second         // from SIGTERM to SIGKILL
	stoppedTurnsSettle = time.Second             // for turns whose CLI was stopped to leave their job for recovery
	outboxFlushTimeout = 1500 * time.Millisecond // for a last attempt at unsent replies
)

// shutdownDrain reads shutdownDrainVariable; 0 stops the agent CLIs at once.
func shutdownDrain(get func(string) string) time.Duration {
	raw := get(shutdownDrainVariable)
	if raw == "" {
		return defaultShutdownDrain
	}
	ms, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || ms < 0 {
		log.Warn("⚠️ Invalid %s=%q, using the default %s", shutdownDrainVariable, raw, defaultShutdownDrain)
		return defaultShutdownDrain
	}
	return time.Duration(ms) * time.Millisecond
}

// turnDrain is what a shutdown waits on: *handlers.MessageHandler.
type turnDrain interface {
	RunningTurns() int
	WaitForTurns(ctx context.Context) bool
}

type shutdown struct {
	turns      turnDrain
	stopAgents func(grace time.Duration) (terminated, killed int)
	flush      func(timeout time.Duration) (left int)
	drain      time.Duration
	// hurry ends with a second shutdown signal, which cuts the wait for running turns short.
	hurry context.Context
}

// run waits up to drain for running turns, then stops the agent CLIs of those still running. A stopped turn
// leaves its job in progress and its message unacked, so recovery runs it again at the next start.
func (s shutdown) run() {
	started := time.Now()
	s.drainTurns()
	if left := s.flush(outboxFlushTimeout); left > 0 {
		log.Warn("📤 Shutdown: %d unsent message(s) stay in the outbox for the next start", left)
	}
	log.Info("👋 Shutdown complete in %s", time.Since(started).Round(time.Millisecond))
}

func (s shutdown) drainTurns() {
	log.Info("⏳ Shutdown: waiting up to %s for %d running turn(s)", s.drain, s.turns.RunningTurns())
	started := time.Now()
	waiting, stopWaiting := context.WithTimeout(s.hurry, s.drain)
	ended := s.turns.WaitForTurns(waiting)
	stopWaiting()
	if ended {
		log.Info("✅ Shutdown: all turns ended after %s", time.Since(started).Round(time.Millisecond))
		return
	}
	after := s.drain.String()
	if s.hurry.Err() != nil {
		after = "a second signal"
	}
	log.Warn("⏰ Shutdown: %d turn(s) still running after %s, stopping their agent CLIs", s.turns.RunningTurns(), after)

	terminated, killed := s.stopAgents(agentStopGrace)
	log.Info("🛑 Shutdown: sent SIGTERM to %d agent CLI process group(s), SIGKILL to %d still running after %s",
		terminated, killed, agentStopGrace)

	settling, stopSettling := context.WithTimeout(context.Background(), stoppedTurnsSettle)
	defer stopSettling()
	if !s.turns.WaitForTurns(settling) {
		log.Warn(
			"⚠️ Shutdown: %d turn(s) still running after their CLI was stopped; recovery runs them at the next start",
			s.turns.RunningTurns(),
		)
	}
}

// shutDown runs after the socket is closed, while everything the turns use is still up. Nothing waits
// without a bound: blockingWorkerPool.StopWait waited for queued turns too, and a turn that started on a
// closed socket waited for it forever.
func (cr *CmdRunner) shutDown() {
	handlers.MarkShuttingDown()
	cr.connectionState.Close()
	if cr.poolCancel != nil {
		cr.poolCancel()
	}
	if cr.messagePoller != nil {
		cr.messagePoller.Stop()
	}

	hurry, stopHurry := newShutdownContext()
	defer stopHurry()
	shutdown{
		turns:      cr.messageHandler,
		stopAgents: clients.StopAgentProcesses,
		flush:      cr.messageSender.FlushOutbox,
		drain:      shutdownDrain(cr.envManager.Get),
		hurry:      hurry,
	}.run()
}
