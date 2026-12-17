package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nairid/clients"
)

// jobsBackend offers no jobs and counts the polls. While hold is open each poll waits on it.
type jobsBackend struct {
	polls   atomic.Int32
	running atomic.Int32
	overlap atomic.Bool
	hold    chan struct{}
	release sync.Once
}

func newJobsBackend(t *testing.T, holdPolls bool) (*jobsBackend, *clients.AgentsApiClient) {
	t.Helper()
	backend := &jobsBackend{}
	if holdPolls {
		backend.hold = make(chan struct{})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if backend.running.Add(1) > 1 {
			backend.overlap.Store(true)
		}
		defer backend.running.Add(-1)
		backend.polls.Add(1)
		if backend.hold != nil {
			<-backend.hold
		}
		_ = json.NewEncoder(w).Encode(clients.AgentJobsResponse{})
	}))
	t.Cleanup(server.Close)
	// Runs before server.Close, which waits for held polls.
	t.Cleanup(backend.releasePolls)
	return backend, clients.NewAgentsApiClient("k", server.URL, "agent")
}

func (b *jobsBackend) releasePolls() {
	b.release.Do(func() {
		if b.hold != nil {
			close(b.hold)
		}
	})
}

func startPoller(t *testing.T, api *clients.AgentsApiClient, interval time.Duration) *MessagePoller {
	t.Helper()
	poller := NewMessagePoller(api, nil, nil, nil, interval)
	poller.Start()
	t.Cleanup(poller.Stop)
	return poller
}

func TestMessagePoller_PollsRightAfterConnect(t *testing.T) {
	backend, api := newJobsBackend(t, false)
	poller := startPoller(t, api, time.Hour)

	poller.PollAfterConnect()

	eventually(t, "a poll right after connect, not an hour later", func() bool { return backend.polls.Load() == 1 })
}

// Connects during a running poll add one poll after it, never a second poll at the same time.
func TestMessagePoller_CoalescesConnectsDuringAPoll(t *testing.T) {
	backend, api := newJobsBackend(t, true)
	poller := startPoller(t, api, time.Hour)

	poller.PollAfterConnect()
	eventually(t, "the first poll to start", func() bool { return backend.polls.Load() == 1 })
	poller.PollAfterConnect()
	poller.PollAfterConnect()
	poller.PollAfterConnect()
	backend.releasePolls()

	eventually(t, "one follow-up poll", func() bool { return backend.polls.Load() == 2 })
	time.Sleep(200 * time.Millisecond)
	if got := backend.polls.Load(); got != 2 {
		t.Errorf("polled %d times, want 2: the connects during the first poll should add one poll", got)
	}
	if backend.overlap.Load() {
		t.Error("two polls ran at the same time")
	}
}

func TestMessagePoller_StillPollsOnEveryTick(t *testing.T) {
	backend, api := newJobsBackend(t, false)
	startPoller(t, api, 20*time.Millisecond)

	eventually(t, "polls on the tick", func() bool { return backend.polls.Load() >= 3 })
}
