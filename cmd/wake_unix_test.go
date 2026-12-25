//go:build !windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ioserver "github.com/zishang520/socket.io/servers/socket/v3"

	"nairid/clients"
	"nairid/core/env"
	"nairid/handlers"
	"nairid/models"
	"nairid/usecases"
)

// slowReconnectBackoff makes the backoff far longer than any test waits, so a quick reconnect can only
// come from the wake.
func slowReconnectBackoff(t *testing.T) {
	t.Helper()
	initial, maxInterval := reconnectBackoffInitial, reconnectBackoffMax
	reconnectBackoffInitial, reconnectBackoffMax = time.Hour, time.Hour
	t.Cleanup(func() { reconnectBackoffInitial, reconnectBackoffMax = initial, maxInterval })
}

func newWakeTestRunner(t *testing.T, backendURL string) *CmdRunner {
	t.Helper()
	t.Setenv("NAIRI_CONFIG_DIR", t.TempDir())
	t.Setenv("NAIRI_AGENT_ID", "wake-test")
	envManager, err := env.NewEnvManager()
	if err != nil {
		t.Fatal(err)
	}
	appState := models.NewAppState("wake-test", filepath.Join(t.TempDir(), "state.json"))
	connectionState := handlers.NewConnectionState()
	apiClient := clients.NewAgentsApiClient("nairid_test", backendURL, "wake-test")
	poller := handlers.NewMessagePoller(apiClient, nil, nil, appState, time.Hour)
	t.Cleanup(poller.Stop)
	return &CmdRunner{
		appState:        appState,
		envManager:      envManager,
		connectionState: connectionState,
		messageSender:   handlers.NewMessageSender(connectionState, apiClient),
		messagePoller:   poller,
		gitUseCase:      usecases.NewGitUseCase(clients.NewGitClient(), appState),
		woke:            make(chan struct{}, 1),
	}
}

func runConnectionLoop(t *testing.T, cr *CmdRunner, backendURL string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		cr.startSocketIOClientWithRetry(ctx, backendURL, "nairid_test")
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("the connection loop kept running after ctx ended")
		}
	})
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// No log capture here: the connection's goroutines log after the test, and swapping the log writer races them.

func TestWakeDropsTheConnectionAndReconnectsAtOnce(t *testing.T) {
	slowReconnectBackoff(t)
	backend := newShutdownBackend(t, true)
	var connections, disconnects atomic.Int32
	backend.onConnect = func(client *ioserver.Socket) {
		// The server library sometimes reports one disconnect twice.
		var once sync.Once
		_ = client.On("disconnect", func(...any) { once.Do(func() { disconnects.Add(1) }) })
		connections.Add(1)
	}
	cr := newWakeTestRunner(t, backend.srv.URL)
	runConnectionLoop(t, cr, backend.srv.URL)
	// The client is connected before the backend's handler runs, which must be there to see the disconnect.
	waitUntil(t, "the first connection", func() bool {
		return connections.Load() == 1 && cr.connectionState.IsConnected()
	})

	cr.onWake(time.Hour)

	waitUntil(t, "the old connection to close", func() bool { return disconnects.Load() == 1 })
	waitUntil(t, "a new connection", func() bool { return connections.Load() == 2 && cr.connectionState.IsConnected() })
}

func TestWakeSkipsTheReconnectBackoff(t *testing.T) {
	slowReconnectBackoff(t)
	backend := newShutdownBackend(t, false)
	cr := newWakeTestRunner(t, backend.srv.URL)
	runConnectionLoop(t, cr, backend.srv.URL)
	waitUntil(t, "the first attempt", func() bool { return backend.attempts.Load() == 1 })
	time.Sleep(time.Second)
	if got := backend.attempts.Load(); got != 1 {
		t.Fatalf("%d attempts before the wake, want 1 with an hour-long backoff", got)
	}

	cr.onWake(time.Hour)

	waitUntil(t, "a connection attempt", func() bool { return backend.attempts.Load() == 2 })
}

func TestWakeReloadsTheEnvFile(t *testing.T) {
	cr := newWakeTestRunner(t, "http://127.0.0.1:0")
	t.Setenv("WAKE_TEST_TOKEN", "")
	_ = os.Unsetenv("WAKE_TEST_TOKEN")
	envFile := filepath.Join(os.Getenv("NAIRI_CONFIG_DIR"), ".env")
	if err := os.WriteFile(envFile, []byte("WAKE_TEST_TOKEN=fresh\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cr.onWake(time.Hour)
	cr.onWake(time.Hour) // a second wake before the loop takes the first must not block

	if got := cr.envManager.Get("WAKE_TEST_TOKEN"); got != "fresh" {
		t.Errorf("WAKE_TEST_TOKEN = %q after the wake, want fresh", got)
	}
	if len(cr.woke) != 1 {
		t.Errorf("%d wakes queued for the connection loop, want 1", len(cr.woke))
	}
}
