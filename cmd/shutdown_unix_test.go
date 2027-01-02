//go:build !windows

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	ioserver "github.com/zishang520/socket.io/servers/socket/v3"

	"nairid/internal/testsupport"
)

func TestShutdownContextEndsOnSIGTERMAndSIGINT(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			ctx, stop := newShutdownContext()
			defer stop()

			if err := syscall.Kill(os.Getpid(), sig); err != nil {
				t.Fatalf("failed to send %s: %v", sig, err)
			}

			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
				t.Fatalf("shutdown context not cancelled by %s", sig)
			}
		})
	}
}

// The socket.io engine only installs its own SIGTERM handler outside .test binaries, so these
// tests run a built nairid against a fake backend.

func TestSIGTERMExitsWhileConnected(t *testing.T) {
	backend := newShutdownBackend(t, true)
	daemon := startNairid(t, backend.srv.URL)

	select {
	case <-backend.connected:
	case <-time.After(30 * time.Second):
		t.Fatalf("nairid never connected:\n%s", daemon.output())
	}

	daemon.terminateAndWait(t)
	if got := backend.attempts.Load(); got != 1 {
		t.Fatalf("expected 1 connection attempt, got %d:\n%s", got, daemon.output())
	}
}

func TestSIGTERMExitsDuringReconnectBackoff(t *testing.T) {
	backend := newShutdownBackend(t, false)
	daemon := startNairid(t, backend.srv.URL)

	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(daemon.output(), "Retrying in") {
		if time.Now().After(deadline) {
			t.Fatalf("nairid never backed off:\n%s", daemon.output())
		}
		time.Sleep(50 * time.Millisecond)
	}
	attempts := backend.attempts.Load()

	daemon.terminateAndWait(t)
	if got := backend.attempts.Load(); got != attempts {
		t.Fatalf("expected no connection attempt after SIGTERM, got %d more:\n%s", got-attempts, daemon.output())
	}
}

// A fake claude that ignores SIGTERM, as its tool processes do, and records its own pid and its child's.
const stubbornClaude = `#!/bin/sh
case "$*" in *--version*) echo "2.1.100 (Claude Code)"; exit 0;; esac
trap '' TERM
echo '{"type":"system","subtype":"init","session_id":"session-e2e"}'
sleep 60 &
echo "$$ $!" > "$CLI_PIDS_FILE.tmp" && mv "$CLI_PIDS_FILE.tmp" "$CLI_PIDS_FILE"
wait
`

// A turn still running when the drain ends has its CLI stopped, and stays in progress and unacked for the
// next start.
func TestSIGTERMStopsALongTurnAndLeavesItForRecovery(t *testing.T) {
	fakeBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(fakeBin, "claude"), []byte(stubbornClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	pidsFile := filepath.Join(t.TempDir(), "cli-pids")
	backend := newShutdownBackend(t, true)
	backend.onConnect = func(client *ioserver.Socket) {
		_ = client.Emit("cc_message", map[string]any{
			"id":   "msg_e2e",
			"type": "start_conversation_v1",
			"payload": map[string]any{
				"job_id": "job_e2e", "message": "a long task", "processed_message_id": "cmsg_e2e", "mode": "ask",
			},
		})
	}
	daemon := startNairid(t, backend.srv.URL,
		"PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"CLI_PIDS_FILE="+pidsFile,
		"NAIRI_SHUTDOWN_DRAIN_MS=500",
	)

	var pids []int
	deadline := time.Now().Add(30 * time.Second)
	for len(pids) != 2 {
		if time.Now().After(deadline) {
			t.Fatalf("the fake claude never started:\n%s", daemon.output())
		}
		time.Sleep(50 * time.Millisecond)
		raw, _ := os.ReadFile(pidsFile)
		pids = pids[:0]
		for _, field := range strings.Fields(string(raw)) {
			if pid, err := strconv.Atoi(field); err == nil {
				pids = append(pids, pid)
			}
		}
	}

	started := time.Now()
	daemon.terminateAndWait(t)
	if took := time.Since(started); took > 10*time.Second {
		t.Errorf("nairid took %s to exit", took)
	}
	out := daemon.output()
	for _, want := range []string{
		"⏳ Shutdown: waiting up to 500ms for 1 running turn(s)",
		"⏰ Shutdown: 1 turn(s) still running after 500ms, stopping their agent CLIs",
		"🛑 Shutdown: sent SIGTERM to 1 agent CLI process group(s), SIGKILL to 1 still running after 2s",
		"🛑 Turn for job job_e2e stopped for shutdown; it runs again after restart",
		"👋 Shutdown complete in",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
	_, shuttingDown, _ := strings.Cut(out, "⏳ Shutdown:")
	if strings.Contains(shuttingDown, "level=ERROR") || strings.Contains(shuttingDown, "❌") {
		t.Errorf("the planned stop was logged as a failure:\n%s", shuttingDown)
	}
	// A killed process still answers signal 0 until init has reaped it.
	gone := time.Now().Add(5 * time.Second)
	for _, pid := range pids {
		for syscall.Kill(pid, 0) == nil && time.Now().Before(gone) {
			time.Sleep(20 * time.Millisecond)
		}
		if syscall.Kill(pid, 0) == nil {
			t.Errorf("process %d of the fake claude outlived nairid", pid)
		}
	}
	for _, request := range backend.messageRequests() {
		if strings.Contains(request, "cmsg_e2e/ack") || strings.Contains(request, "assistant_message_v1") ||
			strings.Contains(request, "system_message_v1") {
			t.Errorf("the stopped turn reached the backend: %s", request)
		}
	}

	job := stateJob(t, daemon.home, "job_e2e")
	if job.Status != "in_progress" || job.ProcessedMessageID != "cmsg_e2e" {
		t.Errorf("state.json holds the job as %+v, want it in progress on cmsg_e2e", job)
	}
}

type savedJob struct {
	Status             string `json:"status"`
	ProcessedMessageID string `json:"processed_message_id"`
}

// stateJob reads the job from the one state.json under home.
func stateJob(t *testing.T, home, jobID string) savedJob {
	t.Helper()
	var paths []string
	_ = filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Name() == "state.json" {
			paths = append(paths, path)
		}
		return nil
	})
	if len(paths) != 1 {
		t.Fatalf("found state files %v, want one", paths)
	}
	raw, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Jobs map[string]savedJob `json:"jobs"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("state.json does not parse: %v\n%s", err, raw)
	}
	return state.Jobs[jobID]
}

type shutdownBackend struct {
	srv           *httptest.Server
	attempts      atomic.Int32
	artifactCalls atomic.Int32
	connected     chan struct{}
	onConnect     func(*ioserver.Socket) // set before nairid starts

	mu       sync.Mutex
	messages []string // each request to the messages API: method, path and body
}

func (b *shutdownBackend) messageRequests() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.messages...)
}

// newShutdownBackend answers the startup API calls. With acceptSocket false, every socket.io
// handshake fails, so nairid keeps backing off.
func newShutdownBackend(t *testing.T, acceptSocket bool) *shutdownBackend {
	t.Helper()
	b := &shutdownBackend{connected: make(chan struct{})}
	io := ioserver.NewServer(nil, nil)
	var once sync.Once
	err := io.On("connection", func(clients ...any) {
		once.Do(func() { close(b.connected) })
		if client, ok := clients[0].(*ioserver.Socket); ok && b.onConnect != nil {
			b.onConnect(client)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	socketHandler := io.ServeHandler(nil)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/agents/env", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"env_vars":[]}`))
	})
	mux.HandleFunc("/api/agents/artifacts", func(w http.ResponseWriter, r *http.Request) {
		b.artifactCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	})
	mux.HandleFunc("/api/agents/messages", b.recordMessageRequest)
	mux.HandleFunc("/api/agents/messages/", b.recordMessageRequest)
	mux.HandleFunc("/socket.io/", func(w http.ResponseWriter, r *http.Request) {
		// A new engine.io session has no sid yet; later polls and the upgrade carry one.
		if r.URL.Query().Get("sid") == "" {
			b.attempts.Add(1)
		}
		if !acceptSocket {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		socketHandler.ServeHTTP(w, r)
	})
	b.srv = testsupport.NewDelayedServer(mux)
	t.Cleanup(func() {
		io.Close(nil)
		// The server leaves some requests of closed sessions unanswered, and Close would wait for them.
		b.srv.CloseClientConnections()
		b.srv.Close()
	})
	return b
}

func (b *shutdownBackend) recordMessageRequest(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	b.mu.Lock()
	b.messages = append(b.messages, r.Method+" "+r.URL.Path+" "+string(body))
	b.mu.Unlock()
}

var (
	nairidBinOnce sync.Once
	nairidBin     string
	nairidBinErr  error
)

// buildNairid builds the daemon once per test run. The name must not end in .test, or the
// socket.io engine skips the signal handler these tests exist for.
func buildNairid(t *testing.T) string {
	t.Helper()
	nairidBinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "nairid-shutdown-test")
		if err != nil {
			nairidBinErr = err
			return
		}
		nairidBin = filepath.Join(dir, "nairid")
		out, err := exec.Command("go", "build", "-o", nairidBin, ".").CombinedOutput()
		if err != nil {
			nairidBinErr = &buildError{err: err, out: string(out)}
		}
	})
	if nairidBinErr != nil {
		t.Fatalf("failed to build nairid: %v", nairidBinErr)
	}
	return nairidBin
}

type buildError struct {
	err error
	out string
}

func (e *buildError) Error() string { return e.err.Error() + "\n" + e.out }

type nairidProcess struct {
	cmd  *exec.Cmd
	out  *syncBuffer
	done chan error
	home string
}

func startNairid(t *testing.T, backendURL string, extraEnv ...string) *nairidProcess {
	t.Helper()
	bin := buildNairid(t)
	home := t.TempDir()
	workDir := t.TempDir()

	out := &syncBuffer{}
	cmd := exec.Command(bin, "--agent=claude")
	cmd.Dir = workDir
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.Env = []string{
		"HOME=" + home,
		"PATH=" + os.Getenv("PATH"),
		"NAIRI_API_KEY=nairid_test",
		"NAIRI_AGENT_ID=shutdown-test",
		"NAIRI_WS_API_URL=" + backendURL,
	}
	cmd.Env = append(cmd.Env, extraEnv...)
	if err := cmd.Start(); err != nil {
		t.Fatalf("failed to start nairid: %v", err)
	}

	p := &nairidProcess{cmd: cmd, out: out, done: make(chan error, 1), home: home}
	go func() { p.done <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-p.done //nolint:errcheck // only waits for the process to end
	})
	return p
}

func (p *nairidProcess) output() string { return p.out.String() }

// terminateAndWait sends SIGTERM and fails unless nairid exits cleanly in time.
func (p *nairidProcess) terminateAndWait(t *testing.T) {
	t.Helper()
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("failed to send SIGTERM: %v", err)
	}
	select {
	case err := <-p.done:
		p.done <- err
		if err != nil {
			t.Fatalf("nairid exited with %v after SIGTERM:\n%s", err, p.output())
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("nairid still running 15s after SIGTERM:\n%s", p.output())
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
