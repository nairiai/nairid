package main

import (
	"fmt"
	"sync"
	"time"

	"nairid/core/log"
)

// processStart is when nairid started, near enough: package variables are set before main runs.
var processStart = time.Now()

// startupReport times the steps of a start and logs them once, when nairid is ready: on its first
// socket connection. Steps that run side by side overlap, so they do not add up.
type startupReport struct {
	mu              sync.Mutex
	env             time.Duration
	mcp             time.Duration
	artifacts       time.Duration
	artifactsCached bool
	artifactsKept   bool
	repos           time.Duration
	pool            time.Duration
	init            time.Duration
	gitChecks       time.Duration
	socket          time.Duration
	socketStarted   time.Time
	connected       bool
}

// socketConnecting marks the first connection attempt.
func (r *startupReport) socketConnecting() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.socketStarted.IsZero() {
		r.socketStarted = time.Now()
	}
}

// socketConnected logs the report on the first connection; reconnects change nothing.
func (r *startupReport) socketConnected() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.connected {
		return
	}
	r.connected = true
	r.socket = time.Since(r.socketStarted)
	log.Info("%s", r.line(time.Since(processStart)))
}

func (r *startupReport) line(total time.Duration) string {
	artifacts := "downloaded"
	if r.artifactsCached {
		artifacts = "cached"
	}
	if r.artifactsKept {
		artifacts = "kept after a failed download"
	}
	return fmt.Sprintf("🚀 nairid ready in %d ms (env %d ms, mcp %d ms, artifacts %d ms %s, repos %d ms, pool %d ms, "+
		"init %d ms, git checks %d ms, socket %d ms)",
		total.Milliseconds(), r.env.Milliseconds(), r.mcp.Milliseconds(), r.artifacts.Milliseconds(), artifacts,
		r.repos.Milliseconds(), r.pool.Milliseconds(), r.init.Milliseconds(), r.gitChecks.Milliseconds(),
		r.socket.Milliseconds())
}
