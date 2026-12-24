package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"nairid/clients"
)

// startMCPBesideEnvVars starts the MCP setup and artifact download of a self-hosted agent's start.
func startMCPBesideEnvVars(t *testing.T, backend *fakeBackend) (*agentMCPStart, *clients.AgentsApiClient) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AGENT_HTTP_PROXY", "")
	recordRetrySleeps(t)
	ts := backend.serve(t)
	client := clients.NewAgentsApiClient(selfHostedAPIKey, ts.URL, "ag_123")
	return startAgentMCPAndArtifacts(client, ts.URL, "ag_123"), client
}

func assertRuleDownloadedTo(t *testing.T, home string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(home, ".config", "nairid", "rules", "style.md")); err != nil {
		t.Errorf("expected the rule downloaded into %s: %v", home, err)
	}
}

func TestAgentMCPStart_KeepsTheSetupMadeBesideTheEnvVars(t *testing.T) {
	backend := &fakeBackend{rule: "Use tabs.\n", keyReplies: []reply{selfHostedKeyReply}, probeReplies: []reply{pong}}
	start, client := startMCPBesideEnvVars(t, backend)

	setup, err := start.wait()

	if err != nil {
		t.Fatal(err)
	}
	if setup.nairi == nil || !client.UsesAgentMCPGateway() || backend.keyCalls != 1 || backend.ruleDownloads != 1 {
		t.Errorf("setup on the gateway %v (client %v), %d key fetch(es), %d rule download(s); want true, true, 1, 1",
			setup.nairi != nil, client.UsesAgentMCPGateway(), backend.keyCalls, backend.ruleDownloads)
	}
	assertRuleDownloadedTo(t, os.Getenv("HOME"))
}

// The env vars land while the setup runs and move HOME. The setup runs again as if they had come first,
// from a client that no longer asks for the gateway's configs.
func TestAgentMCPStart_SetsUpAgainWhenTheEnvVarsChangeWhatItRead(t *testing.T) {
	backend := &fakeBackend{
		rule: "Use tabs.\n", keyReplies: []reply{selfHostedKeyReply, notEnabled}, probeReplies: []reply{pong},
	}
	start, client := startMCPBesideEnvVars(t, backend)
	if err := start.step.wait(); err != nil {
		t.Fatal(err)
	}
	movedHome := t.TempDir()
	t.Setenv("HOME", movedHome)

	setup, err := start.wait()

	if err != nil {
		t.Fatal(err)
	}
	if setup.nairi != nil || client.UsesAgentMCPGateway() || backend.keyCalls != 2 {
		t.Errorf("setup on the gateway %v (client %v), %d key fetch(es); want false, false, 2",
			setup.nairi != nil, client.UsesAgentMCPGateway(), backend.keyCalls)
	}
	assertRuleDownloadedTo(t, movedHome)
}

// With no earlier download to go on with, a download that fails through its retries fails the start.
func TestAgentMCPStart_AFailedDownloadFailsTheStart(t *testing.T) {
	slept := recordArtifactRetrySleeps(t)
	backend := &fakeBackend{
		rule: "Use tabs.\n", keyReplies: []reply{notEnabled},
		ruleFailures: slices.Repeat([]reply{unavailable}, artifactRetryAttempts),
	}
	start, _ := startMCPBesideEnvVars(t, backend)

	if _, err := start.wait(); err == nil {
		t.Fatal("expected the failed rule download to fail the start")
	}
	if backend.ruleDownloads != artifactRetryAttempts || len(*slept) != artifactRetryAttempts-1 || start.artifactsKept {
		t.Errorf("%d rule download(s), %d wait(s), kept %v; want %d, %d, false",
			backend.ruleDownloads, len(*slept), start.artifactsKept, artifactRetryAttempts, artifactRetryAttempts-1)
	}
}
