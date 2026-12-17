package main

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"nairid/clients"
)

// restartAgent sets the agent up as a restarted nairid does: a new API client and agent CLI home, with
// what the last start downloaded still in nairid's home. It reports whether the files were kept.
func restartAgent(t *testing.T, before *agentMCPConfig) (*agentMCPConfig, bool) {
	t.Helper()
	client := clients.NewAgentsApiClient(selfHostedAPIKey, before.apiBaseURL, "ag_123")
	agentHome := t.TempDir()
	writeStaleAgentConfig(t, before.agentType, agentHome)
	cfg := &agentMCPConfig{
		setup: setupAgentMCP(client, before.apiBaseURL, "ag_123"), client: client, apiBaseURL: before.apiBaseURL,
		agentID: "ag_123", agentType: before.agentType, workDir: agentHome, targetHomeDir: agentHome,
	}
	kept, err := fetchAndStoreArtifacts(cfg.client, cfg.setup)
	if err != nil {
		t.Fatal(err)
	}
	if err := processAgentRules(cfg.agentType, cfg.workDir, cfg.targetHomeDir); err != nil {
		t.Fatal(err)
	}
	if err := cfg.writeMCPConfigs(); err != nil {
		t.Fatal(err)
	}
	return cfg, kept
}

func assertRuleDeployed(t *testing.T, cfg *agentMCPConfig) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(cfg.targetHomeDir, deployedRules[cfg.agentType], "style.md")); err != nil {
		t.Errorf("expected the rule deployed in the agent's home: %v", err)
	}
}

func TestRestart_UnchangedArtifactsAreKeptAndStillDeployed(t *testing.T) {
	backend := &fakeBackend{rule: "Use tabs.\n", etag: `"etag_1"`}
	first := agentRun{agentType: "claude", keyReplies: []reply{selfHostedKeyReply}, backend: backend}.start(t)
	if backend.ifNoneMatch != "" || backend.mcpDownloads != 1 || backend.ruleDownloads != 1 {
		t.Fatalf("first start: If-None-Match %q, %d MCP and %d rule download(s); want none, 1 and 1",
			backend.ifNoneMatch, backend.mcpDownloads, backend.ruleDownloads)
	}

	again, kept := restartAgent(t, first)

	if !kept || backend.ifNoneMatch != `"etag_1"` || backend.mcpDownloads != 1 || backend.ruleDownloads != 1 {
		t.Errorf("restart: kept %v, If-None-Match %q, %d MCP and %d rule download(s); want true, %q, 1 and 1",
			kept, backend.ifNoneMatch, backend.mcpDownloads, backend.ruleDownloads, `"etag_1"`)
	}
	assertRuleDeployed(t, again)
	_, servers := readAgentMCPServers(t, "claude", again.targetHomeDir)
	if got, want := serverNames(servers), []string{"fs", "nairi", "private"}; !reflect.DeepEqual(got, want) {
		t.Errorf("MCP servers after a restart = %v, want %v", got, want)
	}
}

func TestRestart_DownloadsAgain(t *testing.T) {
	tests := []struct {
		name          string
		etag          string
		change        func(backend *fakeBackend)
		wantMatch     string // the restart's If-None-Match
		wantNextMatch string // the If-None-Match of the start after it
	}{
		{
			name: "the backend's ETag changed", etag: `"etag_1"`,
			change:    func(backend *fakeBackend) { backend.etag, backend.rule = `"etag_2"`, "Use spaces.\n" },
			wantMatch: `"etag_1"`, wantNextMatch: `"etag_2"`,
		},
		{name: "a backend without ETags", change: func(*fakeBackend) {}},
		{
			name: "the MCP setup changed", etag: `"etag_1"`,
			change:        func(backend *fakeBackend) { backend.keyReplies, backend.keyCalls = []reply{notEnabled}, 0 },
			wantNextMatch: `"etag_1"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backend := &fakeBackend{rule: "Use tabs.\n", etag: tt.etag}
			first := agentRun{agentType: "claude", keyReplies: []reply{selfHostedKeyReply}, backend: backend}.start(t)
			tt.change(backend)

			again, kept := restartAgent(t, first)
			if kept || backend.ifNoneMatch != tt.wantMatch || backend.ruleDownloads != 2 {
				t.Errorf("restart: kept %v, If-None-Match %q, %d rule download(s); want false, %q, 2",
					kept, backend.ifNoneMatch, backend.ruleDownloads, tt.wantMatch)
			}
			assertRuleDeployed(t, again)

			restartAgent(t, again)
			if backend.ifNoneMatch != tt.wantNextMatch {
				t.Errorf("the start after: If-None-Match %q, want %q", backend.ifNoneMatch, tt.wantNextMatch)
			}
		})
	}
}

// A refresh whose download fails writes nothing: the last full download and its record stay, so the
// next start skips the download once the backend is back to that list.
func TestRestart_AfterAFailedDownloadKeepsTheLastOne(t *testing.T) {
	backend := &fakeBackend{rule: "Use tabs.\n", etag: `"etag_1"`}
	first := agentRun{agentType: "claude", keyReplies: []reply{selfHostedKeyReply}, backend: backend}.start(t)
	recordArtifactRetrySleeps(t)

	backend.etag, backend.rule = `"etag_2"`, "Use spaces.\n"
	backend.ruleFailures = slices.Repeat([]reply{unavailable}, artifactRetryAttempts)
	if err := first.refresh(); err == nil {
		t.Fatal("expected the refresh to fail on the rule's download")
	}
	assertRuleContent(t, "Use tabs.\n")

	backend.etag, backend.rule = `"etag_1"`, "Use tabs.\n"
	again, kept := restartAgent(t, first)
	if !kept || backend.ifNoneMatch != `"etag_1"` {
		t.Errorf("restart after a failed download: kept %v, If-None-Match %q; want the last download kept",
			kept, backend.ifNoneMatch)
	}
	assertRuleDeployed(t, again)
}

// assertRuleContent checks the rule nairid downloaded into its own home.
func assertRuleContent(t *testing.T, want string) {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".config", "eksecd", "rules", "style.md"))
	if err != nil || string(content) != want {
		t.Errorf("the downloaded rule = %q, %v; want %q", content, err, want)
	}
}

// A turn can edit a downloaded file. As when every start downloaded everything, the next start
// puts back what the backend has.
func TestRestart_AnEditedFileIsDownloadedAgain(t *testing.T) {
	backend := &fakeBackend{rule: "Use tabs.\n", etag: `"etag_1"`}
	first := agentRun{agentType: "claude", keyReplies: []reply{selfHostedKeyReply}, backend: backend}.start(t)
	rule := filepath.Join(os.Getenv("HOME"), ".config", "eksecd", "rules", "style.md")
	if err := os.WriteFile(rule, []byte("Use spaces.\n"), 0644); err != nil {
		t.Fatal(err)
	}

	_, kept := restartAgent(t, first)

	if kept || backend.ifNoneMatch != "" || backend.ruleDownloads != 2 {
		t.Errorf("restart after an edit: kept %v, If-None-Match %q, %d rule download(s); want false, none, 2",
			kept, backend.ifNoneMatch, backend.ruleDownloads)
	}
	if content, err := os.ReadFile(rule); err != nil || string(content) != "Use tabs.\n" {
		t.Errorf("the rule after a restart = %q, %v; want the backend's", content, err)
	}
}

// An edit while a retry waits, or while a list request is on its way, would get a 304 for files the
// download no longer matches. The list is asked for whole instead.
func TestRestart_AFileEditedDuringTheListRequestIsDownloadedAgain(t *testing.T) {
	rule := func() string { return filepath.Join(os.Getenv("HOME"), ".config", "eksecd", "rules", "style.md") }
	edit := func() { _ = os.WriteFile(rule(), []byte("Use spaces.\n"), 0644) }
	tests := []struct {
		name          string
		listFailures  []reply
		editInWait    bool
		editInRequest bool
		wantLists     int
	}{
		{name: "while a retry waits", listFailures: []reply{badGateway}, editInWait: true, wantLists: 2},
		{name: "while the request is on its way", editInRequest: true, wantLists: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backend := &fakeBackend{rule: "Use tabs.\n", etag: `"etag_1"`}
			first := agentRun{agentType: "claude", keyReplies: []reply{selfHostedKeyReply}, backend: backend}.start(t)
			recordArtifactRetrySleeps(t)
			if tt.editInWait {
				artifactRetrySleep = func(time.Duration) { edit() }
			}
			if tt.editInRequest {
				backend.onList = sync.OnceFunc(edit)
			}
			backend.listFailures = tt.listFailures
			listsBefore, downloadsBefore := backend.listCalls, backend.ruleDownloads

			start, err := startAgain(t, first)

			if err != nil || start.artifactsCached {
				t.Fatalf("start = %v, cached %v; want the files downloaded again", err, start.artifactsCached)
			}
			lists, downloads := backend.listCalls-listsBefore, backend.ruleDownloads-downloadsBefore
			if lists != tt.wantLists || backend.ifNoneMatch != "" || downloads != 1 {
				t.Errorf("%d list request(s), the last with If-None-Match %q, %d rule download(s); want %d, none, 1",
					lists, backend.ifNoneMatch, downloads, tt.wantLists)
			}
			assertRuleContent(t, "Use tabs.\n")
		})
	}
}
