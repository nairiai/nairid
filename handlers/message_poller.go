package handlers

import (
	"encoding/json"
	"sync"
	"time"

	"nairid/clients"
	"nairid/core/log"
	"nairid/models"
)

const (
	// maxConsecutiveFailures caps the backoff multiplier
	maxConsecutiveFailures = 3 // 30s → 60s → 120s → 120s
)

// MessagePoller polls the HTTP API for unacked messages as a redundancy layer.
// WS remains the primary real-time channel; polling catches any missed messages.
type MessagePoller struct {
	apiClient           *clients.AgentsApiClient
	dispatcher          *JobDispatcher
	messageHandler      *MessageHandler
	appState            *models.AppState
	pollInterval        time.Duration
	stopChan            chan struct{}
	consecutiveFailures int
	once                sync.Once
	// Holds one request, so connects during a running poll add a single poll after it.
	connectPolls chan struct{}
}

// NewMessagePoller creates a new MessagePoller instance.
func NewMessagePoller(
	apiClient *clients.AgentsApiClient,
	dispatcher *JobDispatcher,
	messageHandler *MessageHandler,
	appState *models.AppState,
	pollInterval time.Duration,
) *MessagePoller {
	return &MessagePoller{
		apiClient:      apiClient,
		dispatcher:     dispatcher,
		messageHandler: messageHandler,
		appState:       appState,
		pollInterval:   pollInterval,
		stopChan:       make(chan struct{}),
		connectPolls:   make(chan struct{}, 1),
	}
}

// Start begins the polling loop in a goroutine.
// Safe to call multiple times (e.g. on WS reconnect) — only the first call spawns the goroutine.
func (mp *MessagePoller) Start() {
	mp.once.Do(func() {
		go mp.run()
	})
}

// PollAfterConnect polls right away instead of at the next tick. The backend pushes queued
// messages on connect, and one that push misses would otherwise wait a full interval.
func (mp *MessagePoller) PollAfterConnect() {
	select {
	case mp.connectPolls <- struct{}{}:
	default:
		// A poll is already waiting to run and will see the same messages.
	}
}

func (mp *MessagePoller) run() {
	log.Info("📡 MessagePoller: Started polling every %s", mp.pollInterval)

	for {
		interval := mp.currentInterval()
		timer := time.NewTimer(interval)

		select {
		case <-timer.C:
			mp.pollAndDispatch()
		case <-mp.connectPolls:
			timer.Stop()
			log.Info("📡 MessagePoller: Socket.IO connected, polling for unacked messages now")
			mp.pollAndDispatch()
		case <-mp.stopChan:
			timer.Stop()
			log.Info("📡 MessagePoller: Stopped")
			return
		}
	}
}

// currentInterval returns the poll interval with exponential backoff on failures.
func (mp *MessagePoller) currentInterval() time.Duration {
	if mp.consecutiveFailures == 0 {
		return mp.pollInterval
	}

	backoff := mp.pollInterval
	failures := mp.consecutiveFailures
	if failures > maxConsecutiveFailures {
		failures = maxConsecutiveFailures
	}
	for i := 0; i < failures; i++ {
		backoff *= 2
	}

	return backoff
}

func (mp *MessagePoller) pollAndDispatch() {
	log.Info("📡 MessagePoller: Polling for unacked messages...")

	sentAt := time.Now()
	resp, err := mp.apiClient.FetchAgentJobs()
	if err != nil {
		mp.consecutiveFailures++
		nextInterval := mp.currentInterval()
		log.Warn("📡 MessagePoller: Failed to fetch agent jobs (retry in %s): %v", nextInterval, err)
		return
	}

	mp.consecutiveFailures = 0

	totalMessages := 0
	for _, job := range resp.Jobs {
		for range job.Messages {
			totalMessages++
		}
	}
	log.Info("📡 MessagePoller: Fetched %d jobs, %d unacked messages", len(resp.Jobs), totalMessages)

	for _, job := range resp.Jobs {
		if mp.releasedSince(job.ID, sentAt) {
			continue
		}
		_, jobExists := mp.appState.GetJobData(job.ID)
		log.Info("📡 MessagePoller: Processing job %s (exists_locally=%v, messages=%d)", job.ID, jobExists, len(job.Messages))

		if job.StopRequested {
			// The backend acked every message the stop ended, so a dropped message this poll
			// still lists was sent after the press and has to run.
			for _, droppedID := range mp.messageHandler.stopTurn(job.ID, job.StopRequestedBy, job.StopRequestedAt) {
				mp.dispatcher.ForgetMessage(droppedID)
			}
		}

		for _, msg := range job.Messages {
			if msg.Type == "" {
				continue
			}

			// Extract ProcessedMessageID to check if already seen/processed
			processedMsgID := mp.extractProcessedMessageID(msg)

			// Its turn finished but the ack did not land: ack again, do not rerun.
			if processedMsgID != "" && mp.dispatcher.IsMessageDone(processedMsgID) {
				log.Info("📡 MessagePoller: Message %s already handled, acking only", msg.ID)
				if err := mp.apiClient.AckMessage(msg.ID); err != nil {
					log.Warn("📡 MessagePoller: Failed to ack handled message %s: %v", msg.ID, err)
				}
				continue
			}
			// Queued or running here: it gets acked when its turn ends.
			if processedMsgID != "" && mp.dispatcher.IsMessageInFlight(processedMsgID) {
				log.Info("📡 MessagePoller: Message %s already queued or running, skipping", msg.ID)
				// It may be the job's start, still preparing the job: a second start would replace it.
				jobExists = true
				continue
			}

			if mp.dispatcher.unreadAtStopSince(processedMsgID, sentAt) {
				log.Info("📡 MessagePoller: Message %s was stopped after this poll was sent, left for the next poll", msg.ID)
				jobExists = true
				continue
			}

			// The released stop can also land while this job's messages are being dispatched.
			if mp.releasedSince(job.ID, sentAt) {
				break
			}

			if !jobExists {
				reopened, err := mp.appState.ReopenJob(job.ID)
				if err != nil {
					log.Warn("📡 MessagePoller: Failed to save that job %s is open again: %v", job.ID, err)
				}
				if reopened {
					log.Info("📡 MessagePoller: Job %s had ended here and goes on with message %s", job.ID, msg.ID)
				}
				jobExists = reopened
			}

			var baseMsg models.BaseMessage
			if !jobExists {
				// Job not in local state — upgrade to start_conversation
				log.Info("📡 MessagePoller: Upgrading message %s to start_conversation (job %s not in local state)", msg.ID, job.ID)

				var userPayload models.UserMessagePayload
				if err := json.Unmarshal(msg.Payload, &userPayload); err != nil {
					log.Error("📡 MessagePoller: Failed to unmarshal user payload for start_conversation upgrade: %v", err)
					continue
				}

				startPayload := models.StartConversationPayload{
					JobID:                userPayload.JobID,
					Message:              userPayload.Message,
					ProcessedMessageID:   userPayload.ProcessedMessageID,
					MessageLink:          userPayload.MessageLink,
					Mode:                 models.AgentMode(job.Mode),
					Attachments:          userPayload.Attachments,
					PreviousMessages:     userPayload.PreviousMessages,
					SenderMetadata:       userPayload.SenderMetadata,
					SystemPrompt:         job.SystemPrompt,
					ReasoningEffort:      job.ReasoningEffort,
					ReasoningEffortModel: job.ReasoningEffortModel,
					SessionTimeoutMs:     latestSessionTimeoutMs(userPayload.SessionTimeoutMs, job.SessionTimeoutMs),
				}

				enrichedPayload, err := json.Marshal(startPayload)
				if err != nil {
					log.Error("📡 MessagePoller: Failed to marshal start_conversation payload: %v", err)
					continue
				}

				baseMsg = models.BaseMessage{
					ID:      msg.ID,
					Type:    models.MessageTypeStartConversation,
					Payload: json.RawMessage(enrichedPayload),
				}
				jobExists = true // subsequent messages in same batch are user_message
			} else {
				log.Info("📡 MessagePoller: Dispatching message %s as user_message (job %s exists locally)", msg.ID, job.ID)
				baseMsg = models.BaseMessage{
					ID:      msg.ID,
					Type:    models.MessageTypeUserMessage,
					Payload: msg.Payload,
				}
			}

			// Persisted so a restart replays it even after the backend stops offering it
			// (1h after creation). Every turn outcome takes it off the queue again.
			if err := mp.messageHandler.PersistQueuedMessage(baseMsg); err != nil {
				log.Warn("📡 MessagePoller: Failed to persist message %s: %v", msg.ID, err)
			}
			mp.dispatcher.Dispatch(baseMsg)
			log.Info("📡 MessagePoller: Dispatched message %s (type=%s)", msg.ID, baseMsg.Type)

			// Do NOT ack here — acking happens after the message is fully processed
			// inside HandleMessage. This ensures crash safety: if we crash before
			// processing, the message stays unacked and will be re-polled.
		}
	}
}

// A job the backend gave to another agent after this poll was sent is listed as it was before the
// switch: its waiting messages were ended and handed over, and run here as a start they would push
// and open a PR. A later poll sees the switch, so a job given back to this agent still runs.
func (mp *MessagePoller) releasedSince(jobID string, sentAt time.Time) bool {
	if !mp.messageHandler.turns.releasedSince(jobID, sentAt) {
		return false
	}
	log.Info("📡 MessagePoller: Job %s went to another agent after this poll was sent, skipping it", jobID)
	return true
}

// extractProcessedMessageID extracts ProcessedMessageID from a poller message.
func (mp *MessagePoller) extractProcessedMessageID(msg clients.AgentJobMessage) string {
	if msg.Payload == nil {
		return ""
	}

	// Try UserMessagePayload (most common from the HTTP API)
	var userPayload models.UserMessagePayload
	if err := json.Unmarshal(msg.Payload, &userPayload); err == nil && userPayload.ProcessedMessageID != "" {
		return userPayload.ProcessedMessageID
	}

	return ""
}

// Stop gracefully stops the polling loop.
func (mp *MessagePoller) Stop() {
	close(mp.stopChan)
}
