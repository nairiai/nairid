package handlers

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/gammazero/workerpool"

	"nairid/models"
)

// createTestAppState creates an AppState with a temp file for persistence
func createTestAppState(t *testing.T) *models.AppState {
	t.Helper()
	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "test_state.json")
	return models.NewAppState("test-agent", statePath)
}

// createTestAppStateNoPath creates an AppState without persistence (for simple tests)
func createTestAppStateNoPath() *models.AppState {
	return models.NewAppState("test-agent", "")
}

// processWithoutHandling is processJobMessages without a handler for the messages.
func processWithoutHandling(d *JobDispatcher, jobID string, ch chan models.BaseMessage) {
	defer d.cleanup(jobID, ch)

	for range ch {
		jobData, exists := d.appState.GetJobData(jobID)
		if !exists {
			return
		}

		// Exit on completed or failed status when channel is empty
		if (jobData.Status == models.JobStatusCompleted || jobData.Status == models.JobStatusFailed) && len(ch) == 0 {
			return
		}
	}
}

func createTestMessage(msgType string, jobID string) models.BaseMessage {
	var payload any
	switch msgType {
	case models.MessageTypeStartConversation:
		payload = models.StartConversationPayload{
			JobID:   jobID,
			Message: "test message",
		}
	case models.MessageTypeUserMessage:
		payload = models.UserMessagePayload{
			JobID:   jobID,
			Message: "test message",
		}
	default:
		payload = nil
	}
	return models.BaseMessage{Type: msgType, Payload: payload}
}

func createTestMessageWithProcessedID(msgType, jobID, processedMsgID string) models.BaseMessage {
	var payload any
	switch msgType {
	case models.MessageTypeStartConversation:
		payload = models.StartConversationPayload{
			JobID:              jobID,
			Message:            "test message",
			ProcessedMessageID: processedMsgID,
		}
	case models.MessageTypeUserMessage:
		payload = models.UserMessagePayload{
			JobID:              jobID,
			Message:            "test message",
			ProcessedMessageID: processedMsgID,
		}
	default:
		payload = nil
	}
	return models.BaseMessage{Type: msgType, Payload: payload}
}

func TestExtractJobID(t *testing.T) {
	appState := createTestAppStateNoPath()
	wp := workerpool.New(1)
	defer wp.StopWait()

	dispatcher := NewJobDispatcher(nil, wp, appState)

	tests := []struct {
		name     string
		msg      models.BaseMessage
		expected string
	}{
		{
			name:     "StartConversation message",
			msg:      createTestMessage(models.MessageTypeStartConversation, "job-123"),
			expected: "job-123",
		},
		{
			name:     "UserMessage message",
			msg:      createTestMessage(models.MessageTypeUserMessage, "job-456"),
			expected: "job-456",
		},
		{
			name:     "CheckIdleJobs message (no job ID)",
			msg:      models.BaseMessage{Type: models.MessageTypeCheckIdleJobs, Payload: nil},
			expected: "",
		},
		{
			name:     "Unknown message type",
			msg:      models.BaseMessage{Type: "unknown_type", Payload: nil},
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := dispatcher.extractJobID(tt.msg)
			if result != tt.expected {
				t.Errorf("extractJobID() = %q, want %q", result, tt.expected)
			}
		})
	}
}

func TestCleanupRemovesChannelFromActiveJobs(t *testing.T) {
	appState := createTestAppStateNoPath()
	wp := workerpool.New(2)
	defer wp.StopWait()

	dispatcher := NewJobDispatcher(nil, wp, appState)

	jobID := "job-123"
	ch := make(chan models.BaseMessage, 100)

	dispatcher.mutex.Lock()
	dispatcher.activeJobs[jobID] = ch
	dispatcher.mutex.Unlock()

	// Verify channel exists
	dispatcher.mutex.Lock()
	_, exists := dispatcher.activeJobs[jobID]
	dispatcher.mutex.Unlock()
	if !exists {
		t.Fatal("Expected channel to exist before cleanup")
	}

	// Call cleanup
	dispatcher.cleanup(jobID, ch)

	// Verify channel was removed
	dispatcher.mutex.Lock()
	_, exists = dispatcher.activeJobs[jobID]
	dispatcher.mutex.Unlock()
	if exists {
		t.Error("Expected channel to be removed after cleanup")
	}
}

func TestDispatcher_DuplicateStartConversation(t *testing.T) {
	appState := createTestAppState(t)
	wp := workerpool.New(2)
	defer wp.StopWait()

	dispatcher := NewJobDispatcher(nil, wp, appState)

	// Manually create channel to receive messages (skip actual processing)
	ch := make(chan models.BaseMessage, 100)
	dispatcher.mutex.Lock()
	dispatcher.activeJobs["job-123"] = ch
	dispatcher.mutex.Unlock()

	// Dispatch same StartConversation twice (same ProcessedMessageID)
	msg := createTestMessageWithProcessedID(
		models.MessageTypeStartConversation,
		"job-123",
		"processed-msg-001",
	)

	dispatcher.Dispatch(msg)
	dispatcher.Dispatch(msg) // duplicate

	// Only one message should be in the channel
	if len(ch) != 1 {
		t.Errorf("Expected 1 message in channel (duplicate filtered), got %d", len(ch))
	}
}

func TestDispatcher_DuplicateUserMessage(t *testing.T) {
	appState := createTestAppState(t)
	wp := workerpool.New(2)
	defer wp.StopWait()

	dispatcher := NewJobDispatcher(nil, wp, appState)

	ch := make(chan models.BaseMessage, 100)
	dispatcher.mutex.Lock()
	dispatcher.activeJobs["job-456"] = ch
	dispatcher.mutex.Unlock()

	// Dispatch same UserMessage twice
	msg := createTestMessageWithProcessedID(
		models.MessageTypeUserMessage,
		"job-456",
		"processed-msg-002",
	)

	dispatcher.Dispatch(msg)
	dispatcher.Dispatch(msg) // duplicate

	if len(ch) != 1 {
		t.Errorf("Expected 1 message in channel (duplicate filtered), got %d", len(ch))
	}
}

func TestDispatcher_DifferentMessagesNotDeduplicated(t *testing.T) {
	appState := createTestAppState(t)
	wp := workerpool.New(2)
	defer wp.StopWait()

	dispatcher := NewJobDispatcher(nil, wp, appState)

	ch := make(chan models.BaseMessage, 100)
	dispatcher.mutex.Lock()
	dispatcher.activeJobs["job-789"] = ch
	dispatcher.mutex.Unlock()

	// Dispatch two different messages (different ProcessedMessageIDs)
	msg1 := createTestMessageWithProcessedID(
		models.MessageTypeUserMessage,
		"job-789",
		"processed-msg-003",
	)
	msg2 := createTestMessageWithProcessedID(
		models.MessageTypeUserMessage,
		"job-789",
		"processed-msg-004",
	)

	dispatcher.Dispatch(msg1)
	dispatcher.Dispatch(msg2)

	// Both messages should be in the channel
	if len(ch) != 2 {
		t.Errorf("Expected 2 messages in channel (different IDs), got %d", len(ch))
	}
}

func TestDispatcher_DoneMessageCleanup(t *testing.T) {
	appState := createTestAppState(t)
	wp := workerpool.New(2)
	defer wp.StopWait()

	dispatcher := NewJobDispatcher(nil, wp, appState)
	ch := make(chan models.BaseMessage, 100)
	dispatcher.activeJobs["job-cleanup"] = ch

	if err := appState.FinishMessage("old-msg-id", time.Now().Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := appState.FinishMessage("recent-msg-id", time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	dispatcher.lastCleanup = time.Now().Add(-15 * time.Minute)

	dispatcher.Dispatch(createTestMessageWithProcessedID(models.MessageTypeUserMessage, "job-cleanup", "new-msg-id"))

	if appState.IsMessageDone("old-msg-id") {
		t.Error("expected a done message older than the TTL to be cleaned up")
	}
	if !appState.IsMessageDone("recent-msg-id") {
		t.Error("expected a recent done message to be kept")
	}
	if !dispatcher.IsMessageInFlight("new-msg-id") {
		t.Error("expected the dispatched message to be in flight")
	}
}

func TestDispatcher_EmptyProcessedMessageID(t *testing.T) {
	appState := createTestAppState(t)
	wp := workerpool.New(2)
	defer wp.StopWait()

	dispatcher := NewJobDispatcher(nil, wp, appState)
	ch := make(chan models.BaseMessage, 100)
	dispatcher.activeJobs["job-empty"] = ch

	dispatcher.Dispatch(createTestMessageWithProcessedID(models.MessageTypeUserMessage, "job-empty", ""))
	dispatcher.Dispatch(createTestMessageWithProcessedID(models.MessageTypeUserMessage, "job-empty", ""))

	if len(ch) != 2 {
		t.Errorf("Expected 2 messages (empty IDs not deduplicated), got %d", len(ch))
	}
	if dispatcher.IsMessageInFlight("") {
		t.Error("Empty ProcessedMessageID should not be tracked as in flight")
	}
}

// Only a finished message is a duplicate after a restart. One that was merely dispatched
// must run again, since its turn never finished.
func TestDispatcher_OnlyDoneMessagesSurviveRestart(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "test_state.json")
	appState := models.NewAppState("test-agent", statePath)
	wp := workerpool.New(2)
	defer wp.StopWait()

	dispatcher := NewJobDispatcher(nil, wp, appState)
	ch := make(chan models.BaseMessage, 100)
	dispatcher.activeJobs["job-persist"] = ch

	finished := createTestMessageWithProcessedID(models.MessageTypeStartConversation, "job-persist", "persist-msg-001")
	unfinished := createTestMessageWithProcessedID(models.MessageTypeUserMessage, "job-persist", "persist-msg-002")
	dispatcher.Dispatch(finished)
	dispatcher.Dispatch(unfinished)
	if len(ch) != 2 {
		t.Fatalf("Expected 2 messages in channel, got %d", len(ch))
	}
	if err := appState.FinishMessage("persist-msg-001", time.Now()); err != nil {
		t.Fatal(err)
	}

	appState2, _, err := RestoreAppState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	wp2 := workerpool.New(2)
	defer wp2.StopWait()
	dispatcher2 := NewJobDispatcher(nil, wp2, appState2)
	ch2 := make(chan models.BaseMessage, 100)
	dispatcher2.activeJobs["job-persist"] = ch2

	dispatcher2.Dispatch(finished)
	dispatcher2.Dispatch(unfinished)

	if len(ch2) != 1 {
		t.Fatalf("Expected only the unfinished message after restart, got %d", len(ch2))
	}
	if got := dispatcher2.extractProcessedMessageID(<-ch2); got != "persist-msg-002" {
		t.Errorf("redispatched %q, want persist-msg-002", got)
	}
}

// A full job channel used to drop the message. It must stay deliverable by the next poll.
func TestDispatcher_FullChannelLeavesMessageForNextPoll(t *testing.T) {
	appState := createTestAppState(t)
	wp := workerpool.New(1)
	defer wp.StopWait()

	dispatcher := NewJobDispatcher(nil, wp, appState)
	ch := make(chan models.BaseMessage, 1)
	ch <- createTestMessageWithProcessedID(models.MessageTypeUserMessage, "job-full", "filler")
	dispatcher.activeJobs["job-full"] = ch

	dispatcher.Dispatch(createTestMessageWithProcessedID(models.MessageTypeUserMessage, "job-full", "overflow"))

	if dispatcher.IsMessageInFlight("overflow") {
		t.Fatal("a message that did not fit must not stay in flight, or the next poll skips it")
	}
	<-ch
	dispatcher.Dispatch(createTestMessageWithProcessedID(models.MessageTypeUserMessage, "job-full", "overflow"))
	if len(ch) != 1 {
		t.Errorf("redelivery after the channel drained: %d messages, want 1", len(ch))
	}
}

func TestEvictJobFreesWorkerSlotForIdleJob(t *testing.T) {
	// This test reproduces the zombie worker bug:
	// A job finishes processing but its goroutine stays blocked on `for msg := range ch`,
	// holding the worker pool slot. When the idle checker removes the job from AppState,
	// the processor never notices because no new messages arrive. EvictJob closes the
	// channel, which unblocks the range loop and frees the worker slot.
	appState := createTestAppState(t)

	jobID := "job-zombie"
	err := appState.UpdateJobData(jobID, models.JobData{
		JobID:  jobID,
		Status: models.JobStatusInProgress,
	})
	if err != nil {
		t.Fatalf("Failed to create job: %v", err)
	}

	dispatcher := NewJobDispatcher(nil, workerpool.New(1), appState) // single worker slot

	ch := make(chan models.BaseMessage, 100)
	dispatcher.mutex.Lock()
	dispatcher.activeJobs[jobID] = ch
	dispatcher.mutex.Unlock()

	processorDone := make(chan struct{})

	// Start processor — it will process the message then block on `range ch`
	go func() {
		processWithoutHandling(dispatcher, jobID, ch)
		close(processorDone)
	}()

	// Send one message, let it be processed
	ch <- createTestMessage(models.MessageTypeUserMessage, jobID)
	time.Sleep(50 * time.Millisecond)

	// Simulate idle checker: remove from AppState (this alone does NOT unblock the processor)
	err = appState.RemoveJob(jobID)
	if err != nil {
		t.Fatalf("Failed to remove job: %v", err)
	}

	// Without EvictJob, the processor is still blocked. Verify it hasn't exited.
	select {
	case <-processorDone:
		t.Fatal("Processor exited without EvictJob — unexpected (range should still be blocking)")
	case <-time.After(100 * time.Millisecond):
		// Good — processor is still blocked as expected
	}

	// Now call EvictJob — this should close the channel and unblock the processor
	dispatcher.EvictJob(jobID)

	select {
	case <-processorDone:
		// Good — processor exited after EvictJob
	case <-time.After(2 * time.Second):
		t.Error("Processor did not exit after EvictJob — zombie worker bug still present")
	}
}
