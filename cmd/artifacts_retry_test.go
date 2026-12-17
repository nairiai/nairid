package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"nairid/clients"
	"nairid/internal/testsupport"
)

var (
	badGateway      = reply{http.StatusBadGateway, `<html><body>502 Bad Gateway</body></html>`}
	tooManyRequests = reply{http.StatusTooManyRequests, `{"error":"slow down"}`}
	notFound        = reply{http.StatusNotFound, `{"error":"not found"}`}
)

// startAgain runs a start's MCP setup and artifact download against the backend the last start used,
// with what that start left in nairid's home.
func startAgain(t *testing.T, before *agentMCPConfig) (*agentMCPStart, error) {
	t.Helper()
	client := clients.NewAgentsApiClient(selfHostedAPIKey, before.apiBaseURL, "ag_123")
	start := startAgentMCPAndArtifacts(client, before.apiBaseURL, "ag_123")
	_, err := start.wait()
	return start, err
}

func TestStart_RetriesAFailureThatCanPass(t *testing.T) {
	tests := []struct {
		name         string
		listFailures []reply
		ruleFailures []reply
		retryAfter   string
		wantSleeps   []time.Duration
	}{
		{
			// A bad gateway from the edge in front of the backend once cost an agent its start.
			name: "a 502 on a file, then the file", ruleFailures: []reply{badGateway},
			wantSleeps: []time.Duration{4 * time.Second},
		},
		{
			name: "the list lost halfway, then the list", listFailures: []reply{cutOff},
			wantSleeps: []time.Duration{4 * time.Second},
		},
		{
			name: "the waits double", ruleFailures: []reply{unavailable, badGateway, unavailable},
			wantSleeps: []time.Duration{4 * time.Second, 8 * time.Second, 16 * time.Second},
		},
		{
			name: "a longer Retry-After replaces the wait", ruleFailures: []reply{tooManyRequests}, retryAfter: "7",
			wantSleeps: []time.Duration{7 * time.Second},
		},
		{
			name: "a shorter Retry-After leaves the wait", ruleFailures: []reply{unavailable}, retryAfter: "1",
			wantSleeps: []time.Duration{4 * time.Second},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			slept := recordArtifactRetrySleeps(t)
			backend := &fakeBackend{
				rule: "Use tabs.\n", keyReplies: []reply{selfHostedKeyReply}, probeReplies: []reply{pong},
				listFailures: tt.listFailures, ruleFailures: tt.ruleFailures, retryAfter: tt.retryAfter,
			}
			start, _ := startMCPBesideEnvVars(t, backend)

			if _, err := start.wait(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(*slept, tt.wantSleeps) || start.artifactsKept {
				t.Errorf("waits %v, kept %v; want %v, false", *slept, start.artifactsKept, tt.wantSleeps)
			}
			if backend.listCalls != len(tt.listFailures)+1 || backend.ruleDownloads != len(tt.ruleFailures)+1 {
				t.Errorf("%d list request(s), %d rule download(s); want %d, %d",
					backend.listCalls, backend.ruleDownloads, len(tt.listFailures)+1, len(tt.ruleFailures)+1)
			}
			assertRuleDownloadedTo(t, os.Getenv("HOME"))
		})
	}
}

// A 4xx other than 429 can't pass by asking again, so it fails the start at once, as before retries,
// even with an earlier download to go on with.
func TestStart_FailsAtOnceOnAFailureThatCantPass(t *testing.T) {
	tests := []struct {
		name    string
		failure reply
	}{
		{name: "a 404", failure: notFound},
		{name: "a 401", failure: unauthorized},
		{name: "a 400", failure: unknownAgent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backend := &fakeBackend{rule: "Use tabs.\n", etag: `"etag_1"`}
			first := agentRun{agentType: "claude", keyReplies: []reply{selfHostedKeyReply}, backend: backend}.start(t)
			slept := recordArtifactRetrySleeps(t)
			backend.etag = `"etag_2"`
			backend.ruleFailures = slices.Repeat([]reply{tt.failure}, artifactRetryAttempts)
			downloadsBefore := backend.ruleDownloads

			start, err := startAgain(t, first)

			if err == nil || start.artifactsKept {
				t.Fatalf("start = %v, kept %v; want it failed", err, start.artifactsKept)
			}
			if got := backend.ruleDownloads - downloadsBefore; got != 1 || len(*slept) != 0 {
				t.Errorf("%d rule download(s), waits %v; want 1, none", got, *slept)
			}
		})
	}
}

// Once the retries run out, a start goes on with the last full download, says so at ERROR, and tries
// again until the download goes through.
func TestStart_KeepsTheLastDownloadWhenTheBackendKeepsFailing(t *testing.T) {
	allWaits := []time.Duration{4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second}
	tests := []struct {
		name         string
		listFailures []reply
		ruleFailures []reply
		retryAfter   string
		wantSleeps   []time.Duration
	}{
		{
			name: "the list", listFailures: slices.Repeat([]reply{cutOff}, artifactRetryAttempts),
			wantSleeps: allWaits,
		},
		{
			name: "a file", ruleFailures: slices.Repeat([]reply{badGateway}, artifactRetryAttempts),
			wantSleeps: allWaits,
		},
		{
			// Asked again before then, the backend would only fail again.
			name: "a Retry-After past the retries' minute", ruleFailures: []reply{unavailable}, retryAfter: "61",
			wantSleeps: []time.Duration{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backend := &fakeBackend{rule: "Use tabs.\n", etag: `"etag_1"`}
			first := agentRun{agentType: "claude", keyReplies: []reply{selfHostedKeyReply}, backend: backend}.start(t)
			slept := recordArtifactRetrySleeps(t)
			logs := testsupport.CaptureLog(t)
			backend.etag, backend.rule, backend.retryAfter = `"etag_2"`, "Use spaces.\n", tt.retryAfter
			backend.listFailures, backend.ruleFailures = tt.listFailures, tt.ruleFailures

			start, err := startAgain(t, first)

			if err != nil || !start.artifactsKept {
				t.Fatalf("start = %v, kept %v; want the last download kept", err, start.artifactsKept)
			}
			if !reflect.DeepEqual(*slept, tt.wantSleeps) {
				t.Errorf("waits %v, want %v", *slept, tt.wantSleeps)
			}
			assertRuleContent(t, "Use tabs.\n")
			if !strings.Contains(logs.String(), "starting with the last download") {
				t.Errorf("expected an ERROR saying the start kept the last download, got:\n%s", logs.String())
			}

			artifactsRetryInterval = time.Millisecond
			t.Cleanup(func() { artifactsRetryInterval = time.Minute })
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			first.retryKeptArtifacts(ctx)

			if ctx.Err() != nil {
				t.Fatal("the retries after the start never got the download")
			}
			assertRuleContent(t, "Use spaces.\n")
		})
	}
}

// A copy that differs from what the last download wrote is no copy to go on with.
func TestStart_FailsWithoutAnUnchangedDownloadToKeep(t *testing.T) {
	backend := &fakeBackend{rule: "Use tabs.\n", etag: `"etag_1"`}
	first := agentRun{agentType: "claude", keyReplies: []reply{selfHostedKeyReply}, backend: backend}.start(t)
	recordArtifactRetrySleeps(t)
	writeRule(t, "Use spaces.\n")
	backend.ruleFailures = slices.Repeat([]reply{badGateway}, artifactRetryAttempts)

	start, err := startAgain(t, first)

	if err == nil || start.artifactsKept {
		t.Fatalf("start = %v, kept %v; want it failed", err, start.artifactsKept)
	}
}

func writeRule(t *testing.T, content string) {
	t.Helper()
	rule := filepath.Join(os.Getenv("HOME"), ".config", "eksecd", "rules", "style.md")
	if err := os.WriteFile(rule, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// A failed retry loop keeps going until a refresh goes through.
func TestRetryKeptArtifacts_TriesUntilTheDownloadGoesThrough(t *testing.T) {
	backend := &fakeBackend{rule: "Use tabs.\n", etag: `"etag_1"`}
	cfg := agentRun{agentType: "claude", keyReplies: []reply{selfHostedKeyReply}, backend: backend}.start(t)
	recordArtifactRetrySleeps(t)
	backend.etag, backend.rule = `"etag_2"`, "Use spaces.\n"
	backend.ruleFailures = slices.Repeat([]reply{unavailable}, 2*artifactRetryAttempts)
	artifactsRetryInterval = time.Millisecond
	t.Cleanup(func() { artifactsRetryInterval = time.Minute })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cfg.retryKeptArtifacts(ctx)

	if ctx.Err() != nil {
		t.Fatal("the retries never got the download")
	}
	if backend.ruleDownloads != 1+2*artifactRetryAttempts+1 {
		t.Errorf("%d rule download(s), want the first, two failed refreshes and the one that went through",
			backend.ruleDownloads)
	}
	assertRuleContent(t, "Use spaces.\n")
}

func TestEqualJitter_StaysBetweenHalfAndAll(t *testing.T) {
	for range 1000 {
		if got := equalJitter(4 * time.Second); got < 2*time.Second || got > 4*time.Second {
			t.Fatalf("equalJitter(4s) = %s, want 2s to 4s", got)
		}
	}
}
