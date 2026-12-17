package main

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"nairid/internal/testsupport"
)

func TestStartupReport_Line(t *testing.T) {
	report := &startupReport{
		env: 310 * time.Millisecond, mcp: 420 * time.Millisecond, artifacts: 35 * time.Millisecond,
		artifactsCached: true, init: 2100 * time.Millisecond, gitChecks: 900 * time.Millisecond,
		socket: 700 * time.Millisecond,
	}
	want := "🚀 nairid ready in 4123 ms (env 310 ms, mcp 420 ms, artifacts 35 ms cached, repos 0 ms, pool 0 ms, " +
		"init 2100 ms, git checks 900 ms, socket 700 ms)"
	if got := report.line(4123 * time.Millisecond); got != want {
		t.Errorf("line() =\n%s\nwant\n%s", got, want)
	}
	report.artifactsCached = false
	if got := report.line(0); !strings.Contains(got, "artifacts 35 ms downloaded") {
		t.Errorf("line() = %s, want the artifacts downloaded", got)
	}
	report.artifactsKept = true
	if got := report.line(0); !strings.Contains(got, "artifacts 35 ms kept after a failed download") {
		t.Errorf("line() = %s, want the artifacts kept", got)
	}
}

// Logged on the first connection only; reconnects log nothing more.
func TestStartupReport_LogsOnceOnTheFirstConnection(t *testing.T) {
	readyLine := regexp.MustCompile(`🚀 nairid ready in \d+ ms \(env \d+ ms, mcp \d+ ms, ` +
		`artifacts \d+ ms (cached|downloaded), repos \d+ ms, pool \d+ ms, init \d+ ms, ` +
		`git checks \d+ ms, socket \d+ ms\)`)
	logs := testsupport.CaptureLog(t)
	var report startupReport
	report.socketConnecting()
	if strings.Contains(logs.String(), "nairid ready") {
		t.Fatalf("logged ready before the socket connected:\n%s", logs.String())
	}

	report.socketConnected()
	report.socketConnected()

	if got := len(readyLine.FindAllString(logs.String(), -1)); got != 1 {
		t.Errorf("logged the ready line %d times, want once:\n%s", got, logs.String())
	}
}
