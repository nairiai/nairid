package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"github.com/cenkalti/backoff/v4"
	"github.com/zishang520/socket.io/clients/socket/v3"

	"nairid/clients"
	"nairid/core"
	"nairid/core/log"
	"nairid/models"
	"nairid/utils"
)

// OutgoingMessage represents a message to be sent via Socket.IO or HTTP
type OutgoingMessage struct {
	Event string
	Data  any
	// outboxID is set when the message is persisted in the outbox and must be removed once delivered.
	outboxID string
	// waitsForFiles is set when the outbox entry still has files to upload.
	waitsForFiles bool
}

// outboxStore persists replies so a container restart cannot lose them before delivery.
type outboxStore interface {
	AddOutboxMessage(msg models.OutboxMessage) error
	RemoveOutboxMessage(id string) error
	GetAllOutboxMessages() []models.OutboxMessage
}

const (
	outboxRetryInterval = 60 * time.Second
	outboxMaxBackoff    = 10 * time.Minute
	// reconnectSpread keeps the agents a backend restart cut off from all sending at once.
	reconnectSpread = 10 * time.Second
	// maxUploadFailures counts only tries while connected, so an outage never costs a reply its file. With the
	// backoff between them, a broken upload holds a reply back for about 3 minutes.
	maxUploadFailures = 3
)

// httpSubmitter sends messages via the HTTP API (for testability).
type httpSubmitter interface {
	SubmitMessage(msg models.BaseMessage) error
}

// wsEmitter sends messages via WebSocket (for testability).
type wsEmitter interface {
	Emit(ev string, args ...any) error
}

// MessageSender handles queuing and sending messages via WS or HTTP.
// processing_message_v1 is sent via WS (real-time UX signal).
// All other response types are sent via HTTP, with WebSocket fallback on failure.
type MessageSender struct {
	connectionState *ConnectionState
	messageQueue    chan OutgoingMessage
	progressQueue   chan OutgoingMessage
	socketClient    wsEmitter
	socketMu        sync.RWMutex
	apiClient       httpSubmitter
	once            sync.Once

	outbox        outboxStore
	pendingMu     sync.Mutex
	pendingOutbox map[string]bool
	wsTried       map[string]bool
	failures      map[string]int
	retryAt       map[string]time.Time
	kick          chan struct{}
	done          chan struct{}
	idleReporter  *IdleReporter
	unsentFiles   *utils.UnsentFiles
}

// Compile-time interface assertions
var (
	_ httpSubmitter = (*clients.AgentsApiClient)(nil)
	_ wsEmitter     = (*socket.Socket)(nil)
)

// NewMessageSender creates a new MessageSender instance.
// The queue has a buffer of 1 message to ensure blocking until messages are sent.
// This guarantees that jobs are only marked complete after their messages are actually sent.
func NewMessageSender(connectionState *ConnectionState, apiClient *clients.AgentsApiClient) *MessageSender {
	return &MessageSender{
		connectionState: connectionState,
		messageQueue:    make(chan OutgoingMessage, 1),
		progressQueue:   make(chan OutgoingMessage, 1000),
		socketClient:    nil, // Set later via Run()
		apiClient:       apiClient,
		pendingOutbox:   make(map[string]bool),
		wsTried:         make(map[string]bool),
		failures:        make(map[string]int),
		retryAt:         make(map[string]time.Time),
		kick:            make(chan struct{}, 1),
		done:            make(chan struct{}),
	}
}

// newMessageSenderForTest creates a MessageSender with injectable dependencies (for testing).
func newMessageSenderForTest(connectionState *ConnectionState, apiClient httpSubmitter, ws wsEmitter) *MessageSender {
	return &MessageSender{
		connectionState: connectionState,
		messageQueue:    make(chan OutgoingMessage, 1),
		progressQueue:   make(chan OutgoingMessage, 1000),
		socketClient:    ws,
		apiClient:       apiClient,
		pendingOutbox:   make(map[string]bool),
		wsTried:         make(map[string]bool),
		failures:        make(map[string]int),
		retryAt:         make(map[string]time.Time),
		kick:            make(chan struct{}, 1),
		done:            make(chan struct{}),
	}
}

// Run starts the message sender goroutines that process the queues.
// Safe to call multiple times (e.g. on WS reconnect) — only the first call spawns goroutines.
// Subsequent calls update the socket client reference for the existing goroutines.
func (ms *MessageSender) Run(socketClient *socket.Socket) {
	ms.SetSocketClient(socketClient)

	ms.once.Do(func() {
		go ms.processQueue()
		go ms.runProgressSender()
	})
}

// SetOutbox enables durable delivery. Must be called before Run.
func (ms *MessageSender) SetOutbox(store outboxStore) {
	ms.outbox = store
}

// SetUnsentFiles sets where the files of undelivered replies wait. Must be called before Run.
func (ms *MessageSender) SetUnsentFiles(files *utils.UnsentFiles) {
	ms.unsentFiles = files
}

// SetIdleReporter tells r when the outbox gains or loses a reply. Must be called before Run.
func (ms *MessageSender) SetIdleReporter(r *IdleReporter) {
	ms.idleReporter = r
}

// SetSocketClient updates the socket client reference (thread-safe).
func (ms *MessageSender) SetSocketClient(socketClient *socket.Socket) {
	ms.socketMu.Lock()
	ms.socketClient = socketClient
	ms.socketMu.Unlock()
}

// getSocketClient returns the current socket client reference (thread-safe).
func (ms *MessageSender) getSocketClient() wsEmitter {
	ms.socketMu.RLock()
	defer ms.socketMu.RUnlock()
	return ms.socketClient
}

func (ms *MessageSender) processQueue() {
	log.Info("📤 MessageSender: Started processing queue")

	// Retries run on their own goroutine so a reply the backend keeps refusing never holds up new ones.
	go ms.runOutboxRetrier()
	for msg := range ms.messageQueue {
		ms.send(msg)
	}
	log.Info("📤 MessageSender: Queue closed, exiting")
}

// Reconnected resends the undelivered replies soon, past their backoff, instead of when that ends.
func (ms *MessageSender) Reconnected() {
	if ms.outbox == nil || len(ms.outbox.GetAllOutboxMessages()) == 0 {
		return
	}
	time.AfterFunc(rand.N(reconnectSpread), func() {
		if !ms.connectionState.IsConnected() {
			return
		}
		ms.pendingMu.Lock()
		clear(ms.retryAt)
		ms.pendingMu.Unlock()
		ms.kickRetrier()
	})
}

func (ms *MessageSender) runOutboxRetrier() {
	ms.removeLeftoverFiles()
	ms.resendOutbox()
	ticker := time.NewTicker(outboxRetryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ms.done:
			return
		case <-ticker.C:
			ms.resendOutbox()
		case <-ms.kick:
			ms.resendOutbox()
		}
	}
}

func (ms *MessageSender) send(msg OutgoingMessage) {
	if ms.isWSMessage(msg) {
		if !ms.connectionState.WaitForConnection() {
			log.Info("🔌 MessageSender: Socket closed for shutdown, dropping message on event '%s'", msg.Event)
			return
		}
		ms.sendWSWithRetry(msg)
		return
	}
	if msg.outboxID == "" {
		ms.sendHTTPWithRetry(msg)
		return
	}
	if msg.waitsForFiles || ms.waitsBehindOlder(msg.outboxID) {
		// The retrier sends it after its files and its job's older replies, so this loop never waits on them.
		log.Info("📤 MessageSender: Outbox message %s waits for its files or older replies of its job", msg.outboxID)
		ms.settleOutbox(msg.outboxID, false)
		ms.kickRetrier()
		return
	}
	ms.deliverFromOutbox(msg)
}

func (ms *MessageSender) kickRetrier() {
	select {
	case ms.kick <- struct{}{}:
	default:
	}
}

// deliverFromOutbox submits an outbox reply over HTTP only: a WS emit is not acknowledged
// by the backend, so it cannot prove delivery. A failed reply stays for the next resend.
func (ms *MessageSender) deliverFromOutbox(msg OutgoingMessage) {
	ms.settleAttempt(msg, ms.submitHTTPWithRetry(msg))
}

// deliverOnce makes a single attempt, so a pass over many failing replies stays short.
func (ms *MessageSender) deliverOnce(msg OutgoingMessage) bool {
	err := ms.submitHTTPOnce(msg)
	ms.settleAttempt(msg, err)
	return err == nil
}

func (ms *MessageSender) settleAttempt(msg OutgoingMessage, err error) {
	var rejected *clients.StatusError
	if errors.As(err, &rejected) && rejected.Permanent() {
		log.Error("❌ MessageSender: Backend rejected outbox message %s, keeping it: %v", msg.outboxID, err)
		ms.emitRejectedOnce(msg)
	}
	if err != nil {
		log.Warn("⚠️ MessageSender: Outbox message %s not delivered, retrying in %s: %v", msg.outboxID, ms.backOff(msg.outboxID), err)
	}
	ms.settleOutbox(msg.outboxID, err == nil)
}

// backOff schedules the next retry of a failed reply, doubling from outboxRetryInterval up to outboxMaxBackoff.
func (ms *MessageSender) backOff(id string) time.Duration {
	ms.pendingMu.Lock()
	defer ms.pendingMu.Unlock()
	ms.failures[id]++
	wait := outboxRetryInterval
	for i := 1; i < ms.failures[id] && wait < outboxMaxBackoff; i++ {
		wait *= 2
	}
	wait = min(wait, outboxMaxBackoff)
	ms.retryAt[id] = time.Now().Add(wait)
	return wait
}

func (ms *MessageSender) retryDue(id string) bool {
	ms.pendingMu.Lock()
	defer ms.pendingMu.Unlock()
	return !time.Now().Before(ms.retryAt[id])
}

// emitRejectedOnce sends a reply the HTTP endpoint refused over WebSocket, as the pre-outbox
// fallback did. Once per entry per process, since an emit is not a backend ack and the entry stays.
func (ms *MessageSender) emitRejectedOnce(msg OutgoingMessage) {
	if !ms.connectionState.IsConnected() {
		return
	}
	ms.pendingMu.Lock()
	tried := ms.wsTried[msg.outboxID]
	ms.wsTried[msg.outboxID] = true
	ms.pendingMu.Unlock()
	if tried {
		return
	}
	ms.sendWSWithRetry(msg)
}

// persistToOutbox stores the message before it is queued. Returns "" when there is no outbox or the write failed.
func (ms *MessageSender) persistToOutbox(event string, data any) string {
	entry := ms.newOutboxEntry(event, data)
	if entry == nil {
		return ""
	}
	ms.markPending(entry.ID)
	if err := ms.outbox.AddOutboxMessage(*entry); err != nil {
		log.Warn("⚠️ MessageSender: Failed to persist message %s to outbox: %v", entry.ID, err)
		ms.settleOutbox(entry.ID, false)
		return ""
	}
	ms.idleReporter.Changed()
	return entry.ID
}

// newOutboxEntry returns nil when there is no outbox or the message can't be stored.
func (ms *MessageSender) newOutboxEntry(event string, data any) *models.OutboxMessage {
	if ms.outbox == nil {
		return nil
	}
	raw, err := json.Marshal(data)
	if err != nil {
		log.Warn("⚠️ MessageSender: Failed to marshal message for outbox: %v", err)
		return nil
	}
	var baseMsg models.BaseMessage
	_ = json.Unmarshal(raw, &baseMsg)
	id := baseMsg.ID
	if id == "" {
		id = core.NewID("out")
	}
	return &models.OutboxMessage{ID: id, Event: event, Data: raw, QueuedAt: time.Now()}
}

// markPending returns false if the outbox entry is already queued or being sent.
func (ms *MessageSender) markPending(id string) bool {
	ms.pendingMu.Lock()
	defer ms.pendingMu.Unlock()
	if ms.pendingOutbox[id] {
		return false
	}
	ms.pendingOutbox[id] = true
	return true
}

func (ms *MessageSender) settleOutbox(id string, delivered bool) {
	if id == "" || ms.outbox == nil {
		return
	}
	if delivered {
		if err := ms.outbox.RemoveOutboxMessage(id); err != nil {
			log.Warn("⚠️ MessageSender: Failed to remove delivered message %s from outbox: %v", id, err)
		}
		if ms.unsentFiles != nil {
			if err := ms.unsentFiles.Remove(id); err != nil {
				log.Warn("⚠️ MessageSender: Failed to remove the files of delivered message %s: %v", id, err)
			}
		}
		ms.idleReporter.Changed()
	}
	ms.pendingMu.Lock()
	delete(ms.pendingOutbox, id)
	if delivered {
		delete(ms.wsTried, id)
		delete(ms.failures, id)
		delete(ms.retryAt, id)
	}
	ms.pendingMu.Unlock()
}

// resendOutbox retries persisted replies in queue order. A job's later replies wait until
// its earlier ones are delivered, so a completion never overtakes the reply before it.
func (ms *MessageSender) resendOutbox() {
	if ms.outbox == nil {
		return
	}
	blocked := make(map[string]bool)
	for _, entry := range ms.outbox.GetAllOutboxMessages() {
		jobID := outboxJobID(entry.Data)
		if jobID != "" && blocked[jobID] {
			continue
		}
		if !ms.resendEntry(entry) {
			blocked[jobID] = true
		}
	}
}

// waitsBehindOlder reports whether an earlier reply of the same job is still undelivered.
// A refused one holds its job back too: a completion sent past it would close the job and lose it.
func (ms *MessageSender) waitsBehindOlder(id string) bool {
	if ms.outbox == nil {
		return false
	}
	entries := ms.outbox.GetAllOutboxMessages()
	jobID := ""
	for _, entry := range entries {
		if entry.ID == id {
			jobID = outboxJobID(entry.Data)
		}
	}
	if jobID == "" {
		return false
	}
	for _, entry := range entries {
		if entry.ID == id {
			return false
		}
		if outboxJobID(entry.Data) == jobID {
			return true
		}
	}
	return false
}

// resendEntry makes one attempt at a due entry nobody else is sending. Reports whether it left the outbox.
func (ms *MessageSender) resendEntry(entry models.OutboxMessage) bool {
	if !ms.retryDue(entry.ID) || !ms.markPending(entry.ID) {
		return false
	}
	if err := ms.uploadFiles(&entry); err != nil {
		ms.settleAttempt(OutgoingMessage{outboxID: entry.ID}, err)
		return false
	}
	var data models.BaseMessage
	if err := json.Unmarshal(entry.Data, &data); err != nil {
		log.Error("❌ MessageSender: Dropping unreadable outbox message %s: %v", entry.ID, err)
		ms.settleOutbox(entry.ID, true)
		return true
	}
	log.Info("📤 MessageSender: Resending outbox message %s (queued %s)", entry.ID, entry.QueuedAt.Format(time.RFC3339))
	return ms.deliverOnce(OutgoingMessage{Event: entry.Event, Data: data, outboxID: entry.ID})
}

// uploadFiles uploads the files entry still waits for and stores each result, so a restart never uploads one
// twice. An error means the reply has to wait. A file that can't be uploaded leaves a note in the reply.
func (ms *MessageSender) uploadFiles(entry *models.OutboxMessage) error {
	for len(entry.Files) > 0 {
		file := entry.Files[0]
		attachmentID, err := ms.unsentFiles.Upload(entry.ID, file)
		if utils.UploadCanSucceedLater(err) {
			if !ms.connectionState.IsConnected() {
				return fmt.Errorf("uploading %s: %w", file.Name, err)
			}
			file.Failures++
			if file.Failures < maxUploadFailures {
				entry.Files = append([]models.UnsentFile{file}, entry.Files[1:]...)
				ms.storeEntry(*entry)
				return fmt.Errorf("uploading %s: %w", file.Name, err)
			}
		}

		var reply struct {
			models.BaseMessage
			Payload models.AssistantMessagePayload `json:"payload"`
		}
		if err := json.Unmarshal(entry.Data, &reply); err != nil {
			return fmt.Errorf("reading the reply: %w", err)
		}
		if err != nil {
			log.Warn("⚠️ MessageSender: Giving up on file %s of outbox message %s: %v", file.Name, entry.ID, err)
			reply.Payload.AddFileNotes(utils.MissingFileNote(file.Name, err))
		} else {
			reply.Payload.AttachmentIDs = append(reply.Payload.AttachmentIDs, attachmentID)
		}
		data, err := json.Marshal(reply)
		if err != nil {
			return fmt.Errorf("writing the reply: %w", err)
		}
		entry.Data, entry.Files = data, entry.Files[1:]
		ms.storeEntry(*entry)
	}
	return nil
}

func (ms *MessageSender) storeEntry(entry models.OutboxMessage) {
	if err := ms.outbox.AddOutboxMessage(entry); err != nil {
		log.Warn("⚠️ MessageSender: Failed to store outbox message %s: %v", entry.ID, err)
	}
}

func (ms *MessageSender) removeLeftoverFiles() {
	if ms.outbox == nil || ms.unsentFiles == nil {
		return
	}
	waiting := map[string]bool{}
	for _, entry := range ms.outbox.GetAllOutboxMessages() {
		waiting[entry.ID] = true
	}
	if err := ms.unsentFiles.RemoveLeftovers(func(id string) bool { return waiting[id] }); err != nil {
		log.Warn("⚠️ MessageSender: Failed to remove leftover files: %v", err)
	}
}

func outboxJobID(raw json.RawMessage) string {
	var msg struct {
		Payload struct {
			JobID string `json:"job_id"`
		} `json:"payload"`
	}
	_ = json.Unmarshal(raw, &msg)
	return msg.Payload.JobID
}

// isWSMessage checks if the message should be sent via WS (processing_message_v1 only)
func (ms *MessageSender) isWSMessage(msg OutgoingMessage) bool {
	msgBytes, err := json.Marshal(msg.Data)
	if err != nil {
		return true // fallback to WS on marshal error
	}

	var baseMsg models.BaseMessage
	if err := json.Unmarshal(msgBytes, &baseMsg); err != nil {
		return true // fallback to WS on unmarshal error
	}

	return baseMsg.Type == models.MessageTypeProcessingMessage
}

// sendWSWithRetry sends a message via WebSocket with exponential backoff retry logic.
// Returns true if the message was emitted.
func (ms *MessageSender) sendWSWithRetry(msg OutgoingMessage) bool {
	expBackoff := backoff.NewExponentialBackOff()
	expBackoff.InitialInterval = 1 * time.Second
	expBackoff.MaxInterval = 4 * time.Second
	expBackoff.MaxElapsedTime = 10 * time.Second
	expBackoff.Multiplier = 2

	attempt := 0
	operation := func() error {
		attempt++
		err := ms.getSocketClient().Emit(msg.Event, msg.Data)
		if err != nil {
			log.Warn("⚠️ MessageSender: Failed to emit message on event '%s' (attempt %d): %v", msg.Event, attempt, err)
			return err
		}
		log.Info("📤 MessageSender: Successfully sent message via WS on event '%s' (attempt %d)", msg.Event, attempt)
		return nil
	}

	err := backoff.Retry(operation, expBackoff)
	if err != nil {
		log.Error("❌ MessageSender: Failed to emit message on event '%s' after %d attempts: %v", msg.Event, attempt, err)
		return false
	}
	return true
}

// sendHTTPWithRetry sends a message via HTTP with exponential backoff retry logic.
// If all HTTP attempts fail, it falls back to sending via WebSocket.
func (ms *MessageSender) sendHTTPWithRetry(msg OutgoingMessage) {
	if err := ms.submitHTTPWithRetry(msg); err != nil {
		log.Warn("⚠️ MessageSender: HTTP failed: %v. Falling back to WebSocket.", err)
		ms.sendWSFallback(msg)
	}
}

// submitHTTPWithRetry submits a message via HTTP with exponential backoff. A malformed
// message returns a permanent error, since no retry can deliver it.
func (ms *MessageSender) submitHTTPWithRetry(msg OutgoingMessage) error {
	msgBytes, err := json.Marshal(msg.Data)
	if err != nil {
		return &clients.StatusError{Code: http.StatusBadRequest, Body: "marshal: " + err.Error()}
	}

	var baseMsg models.BaseMessage
	if err := json.Unmarshal(msgBytes, &baseMsg); err != nil {
		return &clients.StatusError{Code: http.StatusBadRequest, Body: "unmarshal: " + err.Error()}
	}

	expBackoff := backoff.NewExponentialBackOff()
	expBackoff.InitialInterval = 1 * time.Second
	expBackoff.MaxInterval = 4 * time.Second
	expBackoff.MaxElapsedTime = 10 * time.Second
	expBackoff.Multiplier = 2

	attempt := 0
	operation := func() error {
		attempt++
		err := ms.apiClient.SubmitMessage(baseMsg)
		var rejected *clients.StatusError
		if errors.As(err, &rejected) && rejected.Permanent() {
			return backoff.Permanent(err)
		}
		if err != nil {
			log.Warn("⚠️ MessageSender: Failed to submit message via HTTP (attempt %d): %v", attempt, err)
			return err
		}
		log.Info("📤 MessageSender: Successfully sent message via HTTP (attempt %d, type: %s)", attempt, baseMsg.Type)
		return nil
	}

	if err := backoff.Retry(operation, expBackoff); err != nil {
		return fmt.Errorf("after %d attempts: %w", attempt, err)
	}
	return nil
}

// submitHTTPOnce makes one HTTP attempt.
func (ms *MessageSender) submitHTTPOnce(msg OutgoingMessage) error {
	msgBytes, err := json.Marshal(msg.Data)
	if err != nil {
		return &clients.StatusError{Code: http.StatusBadRequest, Body: "marshal: " + err.Error()}
	}
	var baseMsg models.BaseMessage
	if err := json.Unmarshal(msgBytes, &baseMsg); err != nil {
		return &clients.StatusError{Code: http.StatusBadRequest, Body: "unmarshal: " + err.Error()}
	}
	return ms.apiClient.SubmitMessage(baseMsg)
}

// sendWSFallback attempts to deliver a message via WebSocket after HTTP delivery has failed.
// It waits for an active WebSocket connection and retries with exponential backoff.
func (ms *MessageSender) sendWSFallback(msg OutgoingMessage) {
	if !ms.connectionState.WaitForConnection() {
		log.Warn("⚠️ MessageSender: Socket closed for shutdown, dropping message on event '%s'", msg.Event)
		return
	}
	ms.sendWSWithRetry(msg)
}

// runProgressSender processes the progress queue in a separate goroutine.
func (ms *MessageSender) runProgressSender() {
	for msg := range ms.progressQueue {
		ms.sendHTTPWithRetry(msg)
	}
}

// QueueProgressMessage sends a progress message without blocking.
// If the channel is full, the message is dropped (acceptable for progress).
func (ms *MessageSender) QueueProgressMessage(event string, data any) {
	select {
	case ms.progressQueue <- OutgoingMessage{Event: event, Data: data}:
	default:
		log.Warn("⚠️ MessageSender: Progress queue full, dropping message")
	}
}

// FlushOutbox makes one more attempt at every undelivered reply, past its backoff, for up to timeout. It
// returns how many are left; they stay on disk for the next start.
func (ms *MessageSender) FlushOutbox(timeout time.Duration) (left int) {
	if ms.outbox == nil {
		return 0
	}
	ms.pendingMu.Lock()
	clear(ms.retryAt)
	ms.pendingMu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ms.resendOutbox()
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
	return len(ms.outbox.GetAllOutboxMessages())
}

// QueueMessage adds a message to the send queue.
// Blocks until the message is consumed and sent by the MessageSender goroutine.
// This ensures the caller knows the message has been processed before continuing.
func (ms *MessageSender) QueueMessage(event string, data any) {
	log.Info("📥 MessageSender: Queueing message for event '%s'", event)
	msg := OutgoingMessage{Event: event, Data: data}
	if !ms.isWSMessage(msg) {
		msg.outboxID = ms.persistToOutbox(event, data)
	}
	ms.messageQueue <- msg
	log.Info("📤 MessageSender: Message for event '%s' has been consumed by sender", event)
}

// QueueMessageWith is QueueMessage for a reply that must reach disk in one write with the caller's
// own state. persist does that write and gets the outbox entry, nil when there is no outbox. A
// failed write sends nothing: the disk still has the turn running, so a restart would answer again.
func (ms *MessageSender) QueueMessageWith(
	event string, data any, files []models.UnsentFile, persist func(entry *models.OutboxMessage) error,
) error {
	return ms.QueueMessagesWith(event, []any{data}, files, func(entries []*models.OutboxMessage) error {
		return persist(entries[0])
	})
}

// QueueMessagesWith is QueueMessageWith for replies of one job that belong in the same write. They go out in
// order, and files belong to the first.
func (ms *MessageSender) QueueMessagesWith(
	event string, replies []any, files []models.UnsentFile, persist func(entries []*models.OutboxMessage) error,
) error {
	log.Info("📥 MessageSender: Queueing %d message(s) for event '%s'", len(replies), event)
	messages := make([]OutgoingMessage, len(replies))
	entries := make([]*models.OutboxMessage, len(replies))
	for i, data := range replies {
		messages[i] = OutgoingMessage{Event: event, Data: data}
		entries[i] = ms.newOutboxEntry(event, data)
		if entries[i] == nil {
			continue
		}
		if i > 0 && entries[i-1] != nil && !entries[i].QueuedAt.After(entries[i-1].QueuedAt) {
			entries[i].QueuedAt = entries[i-1].QueuedAt.Add(time.Nanosecond)
		}
		ms.markPending(entries[i].ID)
		messages[i].outboxID = entries[i].ID
	}
	if entries[0] != nil {
		entries[0].Files = files
		messages[0].waitsForFiles = len(files) > 0
	}
	if err := persist(entries); err != nil {
		for _, msg := range messages {
			ms.settleOutbox(msg.outboxID, false)
		}
		return err
	}
	ms.idleReporter.Changed()
	for _, msg := range messages {
		ms.messageQueue <- msg
	}
	log.Info("📤 MessageSender: Message for event '%s' has been consumed by sender", event)
	return nil
}

// QueueMessageLater persists a reply for the sender to deliver once it runs, without waiting.
// For callers that run before the sender starts, such as startup recovery.
func (ms *MessageSender) QueueMessageLater(event string, data any) {
	msg := OutgoingMessage{Event: event, Data: data}
	if !ms.isWSMessage(msg) {
		if id := ms.persistToOutbox(event, data); id != "" {
			// Not pending: the sender's first resend picks it up.
			ms.pendingMu.Lock()
			delete(ms.pendingOutbox, id)
			ms.pendingMu.Unlock()
			return
		}
	}
	go ms.QueueMessage(event, data)
}

// QueueMessageLaterWith is QueueMessageWith for callers that run before the sender starts.
func (ms *MessageSender) QueueMessageLaterWith(event string, data any, persist func(entry *models.OutboxMessage) error) error {
	entry := ms.newOutboxEntry(event, data)
	if err := persist(entry); err != nil {
		return err
	}
	if entry == nil {
		go ms.QueueMessage(event, data)
	}
	return nil
}

// Close closes the message queue, causing Run() to exit.
// Should be called during graceful shutdown.
func (ms *MessageSender) Close() {
	close(ms.done)
	close(ms.messageQueue)
	close(ms.progressQueue)
}
