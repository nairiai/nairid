package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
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
		name          string
		listFailures  []reply
		ruleFailures  []reply
		retryAfter    string
		wantSleeps    []time.Duration
		wantRetryWait time.Duration
	}{
		{
			name: "the list", listFailures: slices.Repeat([]reply{cutOff}, artifactRetryAttempts),
			wantSleeps: allWaits, wantRetryWait: time.Minute,
		},
		{
			name: "a file", ruleFailures: slices.Repeat([]reply{badGateway}, artifactRetryAttempts),
			wantSleeps: allWaits, wantRetryWait: time.Minute,
		},
		{
			// Asked again before then, the backend would only fail again.
			name: "a Retry-After past the retries' minute", ruleFailures: []reply{unavailable}, retryAfter: "61",
			wantSleeps: []time.Duration{}, wantRetryWait: 61 * time.Second,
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

			waits := recordKeptArtifactsWaits(t)
			first.retryKeptArtifacts(context.Background(), start.artifactsRetryAt)

			if want := []time.Duration{tt.wantRetryWait}; !reflect.DeepEqual(*waits, want) {
				t.Errorf("waits before refreshing %v, want %v", *waits, want)
			}
			assertRuleContent(t, "Use spaces.\n")
		})
	}
}

// A Retry-After too long for a start's retries holds off the refreshes after it too, each time it comes.
func TestRetryKeptArtifacts_WaitsOutALongRetryAfter(t *testing.T) {
	backend := &fakeBackend{rule: "Use tabs.\n", etag: `"etag_1"`}
	first := agentRun{agentType: "claude", keyReplies: []reply{selfHostedKeyReply}, backend: backend}.start(t)
	slept := recordArtifactRetrySleeps(t)
	backend.etag, backend.rule, backend.retryAfter = `"etag_2"`, "Use spaces.\n", "300"
	backend.ruleFailures = []reply{tooManyRequests, tooManyRequests}
	downloadsBefore := backend.ruleDownloads

	start, err := startAgain(t, first)
	if err != nil || !start.artifactsKept {
		t.Fatalf("start = %v, kept %v; want the last download kept", err, start.artifactsKept)
	}
	waits := recordKeptArtifactsWaits(t)
	first.retryKeptArtifacts(context.Background(), start.artifactsRetryAt)

	if want := []time.Duration{5 * time.Minute, 5 * time.Minute}; !reflect.DeepEqual(*waits, want) {
		t.Errorf("waits before refreshing %v, want %v", *waits, want)
	}
	if got := backend.ruleDownloads - downloadsBefore; got != 3 || len(*slept) != 0 {
		t.Errorf("%d rule download(s), quick retries %v; want 3, none", got, *slept)
	}
	assertRuleContent(t, "Use spaces.\n")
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
	rule := filepath.Join(os.Getenv("HOME"), ".config", "nairid", "rules", "style.md")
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
	waits := recordKeptArtifactsWaits(t)

	cfg.retryKeptArtifacts(context.Background(), time.Time{})

	// Each wait starts once the refresh before it ended, however long that took.
	if want := slices.Repeat([]time.Duration{time.Minute}, 3); !reflect.DeepEqual(*waits, want) {
		t.Errorf("waits before refreshing %v, want %v", *waits, want)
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

// Each file goes to a private staging folder as it arrives, and into the artifact folders only once all
// are in. No staging folder is left, whether the download goes through or fails.
func TestDownload_StagesEachFileUntilAllAreIn(t *testing.T) {
	tests := []struct {
		name     string
		failures []reply
		wantRule string
	}{
		{name: "goes through", failures: []reply{badGateway}, wantRule: "Use spaces.\n"},
		{name: "fails", failures: []reply{badGateway, notFound}, wantRule: "Use tabs.\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backend := &fakeBackend{rule: "Use tabs.\n", etag: `"etag_1"`}
			first := agentRun{agentType: "claude", keyReplies: []reply{selfHostedKeyReply}, backend: backend}.start(t)
			recordArtifactRetrySleeps(t)
			var stagedWhileRetrying []string
			artifactRetrySleep = func(time.Duration) {
				stagedWhileRetrying = artifactsStaged(t, "*", "*")
				assertRuleContent(t, "Use tabs.\n")
			}
			backend.etag, backend.rule, backend.ruleFailures = `"etag_2"`, "Use spaces.\n", tt.failures

			_, _ = startAgain(t, first)

			if len(stagedWhileRetrying) != 1 || filepath.Base(stagedWhileRetrying[0]) != "0" {
				t.Errorf("staged while the rule was retried: %v, want the MCP config alone", stagedWhileRetrying)
			}
			if left := artifactsStaged(t, "*"); len(left) != 0 {
				t.Errorf("staging folders left behind: %v", left)
			}
			assertRuleContent(t, tt.wantRule)
		})
	}
}

// A store that fails partway puts back the folders and record it replaced, so a turn launched after it
// gets the servers the agent CLI's config still has, and a restart can still skip the download.
func TestRefresh_AFileThatFailsToMovePutsBackTheLastDownload(t *testing.T) {
	backend := &fakeBackend{rule: "Use tabs.\n", etag: `"etag_1"`}
	cfg := agentRun{agentType: "claude", keyReplies: []reply{selfHostedKeyReply}, backend: backend}.start(t)
	before := cfg.claudeAllowRules()
	backend.etag = `"etag_2"`
	backend.strippedConfig = `{"mcpServers":{` + stdioServer + `,"linear":{"type":"http","url":"https://mcp.linear.app/mcp"}}}`
	// The MCP config moves first, then the rule can't: its folder would be the config just moved.
	backend.ruleLocation = "~/.config/eksecd/mcp/servers.json/style.md"

	if err := cfg.refresh(); err == nil {
		t.Fatal("expected the refresh to fail on the rule")
	}

	if got := cfg.claudeAllowRules(); !reflect.DeepEqual(got, before) {
		t.Errorf("allowed after the failed store %v, want the last download's %v", got, before)
	}
	assertRuleContent(t, "Use tabs.\n")
	if left := artifactsStaged(t, "*"); len(left) != 0 {
		t.Errorf("staging folders left behind: %v", left)
	}
	backend.etag = `"etag_1"`
	if _, kept := restartAgent(t, cfg); !kept {
		t.Error("expected a restart to keep the put-back download, its record restored")
	}
}

// When putting back the last download fails too, its copy stays in the staging folder the error names.
func TestRefresh_AFailedPutBackKeepsTheLastDownloadOnDisk(t *testing.T) {
	backend := &fakeBackend{rule: "Use tabs.\n", etag: `"etag_1"`}
	cfg := agentRun{agentType: "claude", keyReplies: []reply{selfHostedKeyReply}, backend: backend}.start(t)
	backend.etag = `"etag_2"`
	backend.ruleLocation = "~/.config/eksecd/mcp/servers.json/style.md"
	renameArtifactPath = func(from, to string) error {
		if strings.HasPrefix(filepath.Base(from), "replaced-") {
			return errors.New("read-only file system")
		}
		return os.Rename(from, to)
	}
	t.Cleanup(func() { renameArtifactPath = os.Rename })

	err := cfg.refresh()

	kept := artifactsStaged(t, "*")
	if err == nil || len(kept) != 1 || !strings.Contains(err.Error(), "recover it from "+kept[0]) {
		t.Fatalf("refresh = %v, staging folders %v; want an error naming the one kept", err, kept)
	}
	content, readErr := os.ReadFile(filepath.Join(kept[0], "replaced-1", "style.md"))
	if readErr != nil || string(content) != "Use tabs.\n" {
		t.Errorf("the last download's rule in %s = %q, %v; want it kept", kept[0], content, readErr)
	}
}

// The message handler shares the start's client and fetches attachments while a refresh runs. The refresh
// publishes a client of its own instead of changing that one, which the race detector would catch.
func TestRefresh_LeavesTheHandlersClientAsItWas(t *testing.T) {
	backend := &fakeBackend{}
	keyReplies := []reply{unknownAgent, selfHostedKeyReply}
	cfg := agentRun{agentType: "claude", keyReplies: keyReplies, backend: backend}.start(t)
	handlerClient := cfg.client
	var fetches atomic.Int64
	stop, stopped := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				stopped <- nil
				return
			default:
			}
			if _, err := handlerClient.FetchAttachment("att_message"); err != nil {
				stopped <- err
				return
			}
			fetches.Add(1)
		}
	}()

	err := cfg.refresh()
	// A few fetches after the refresh, so one reads the client after anything the refresh wrote.
	for after := fetches.Load() + 3; fetches.Load() < after; {
		time.Sleep(time.Millisecond)
	}
	close(stop)

	if fetchErr := <-stopped; err != nil || fetchErr != nil {
		t.Fatalf("refresh = %v, attachment fetch = %v", err, fetchErr)
	}
	if cfg.client == handlerClient || handlerClient.UsesAgentMCPGateway() || !cfg.client.UsesAgentMCPGateway() {
		t.Errorf("refresh onto the gateway: new client %v, handler's on the gateway %v, refresh's %v; "+
			"want true, false, true", cfg.client != handlerClient, handlerClient.UsesAgentMCPGateway(),
			cfg.client.UsesAgentMCPGateway())
	}
}

// artifactsStaged globs under the artifacts' staging folders.
func artifactsStaged(t *testing.T, pattern ...string) []string {
	t.Helper()
	parent := filepath.Join(os.Getenv("HOME"), ".config", "nairid", ".artifacts-download-"+pattern[0])
	found, err := filepath.Glob(filepath.Join(append([]string{parent}, pattern[1:]...)...))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// A refresh that moves a self-hosted agent onto the gateway allows its servers only once the agent CLI's
// config has them, so a turn launched while the download retries, or after it failed, gets what is installed.
// A failed move leaves no gateway use behind either: the next refresh off the gateway keeps the remote servers.
func TestRefresh_ALaunchDuringItsRetriesGetsTheInstalledServers(t *testing.T) {
	backend := &fakeBackend{}
	keyReplies := []reply{unknownAgent, selfHostedKeyReply, unknownAgent, selfHostedKeyReply}
	cfg := agentRun{agentType: "claude", keyReplies: keyReplies, backend: backend}.start(t)
	recordArtifactRetrySleeps(t)
	before := cfg.claudeAllowRules()
	var launchedWhileRetrying [][]string
	artifactRetrySleep = func(time.Duration) {
		launchedWhileRetrying = append(launchedWhileRetrying, cfg.claudeAllowRules())
	}
	backend.listFailures = slices.Repeat([]reply{badGateway}, artifactRetryAttempts)

	if err := cfg.refresh(); err == nil {
		t.Fatal("expected the refresh to fail once its retries ran out")
	}

	want := slices.Repeat([][]string{before}, artifactRetryAttempts-1)
	if !reflect.DeepEqual(launchedWhileRetrying, want) || cfg.current().nairi != nil {
		t.Errorf("allowed while retrying %v, on the gateway %v; want %v each time, false",
			launchedWhileRetrying, cfg.current().nairi != nil, before)
	}
	if got := cfg.claudeAllowRules(); !reflect.DeepEqual(got, before) {
		t.Errorf("allowed after the failed refresh %v, want %v", got, before)
	}
	if err := cfg.refresh(); err != nil {
		t.Fatal(err)
	}
	if got := cfg.claudeAllowRules(); backend.stripAsked || !reflect.DeepEqual(got, before) {
		t.Errorf("after a refresh whose key lookup failed: remote servers left out %v, allowed %v; want false, %v",
			backend.stripAsked, got, before)
	}
	if err := cfg.refresh(); err != nil {
		t.Fatal(err)
	}
	if got := cfg.claudeAllowRules(); !slices.Contains(got, "mcp__nairi") || slices.Contains(before, "mcp__nairi") {
		t.Errorf("allowed %v after the refresh went through, %v before; want mcp__nairi only after", got, before)
	}
}
