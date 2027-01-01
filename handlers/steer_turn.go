package handlers

import (
	"context"
	"fmt"
	"slices"

	"nairid/clients"
	"nairid/core"
	"nairid/core/log"
	"nairid/models"
)

// steerQueue is a job's waiting messages, as its running turn sees them.
type steerQueue interface {
	// takeSteer waits for the next message. A nil message ends the taking: ctx ended or the queue closed. So does
	// one that may not join: it waits, and so does everything behind it.
	takeSteer(ctx context.Context) (taken *takenMessage, payload models.UserMessagePayload, mayJoin bool)
	// giveBack puts taken messages back in front, to run as turns of their own.
	giveBack(messages []models.BaseMessage)
	// finish ends a message whose turn is over.
	finish(message models.BaseMessage)
	// release forgets a message without marking it done, so it runs if the backend offers it again.
	release(taken takenMessage)
}

func queueIf(accepts bool, queue steerQueue) steerQueue {
	if !accepts {
		return nil
	}
	return queue
}

// jobQueue is the steerQueue of a dispatcher's job channel.
type jobQueue struct {
	dispatcher *JobDispatcher
	jobID      string
	ch         chan models.BaseMessage
}

func (q *jobQueue) takeSteer(ctx context.Context) (*takenMessage, models.UserMessagePayload, bool) {
	var payload models.UserMessagePayload
	if ctx.Err() != nil {
		return nil, payload, false
	}
	msg, ok := q.dispatcher.takeGivenBack(q.ch)
	if !ok {
		select {
		case <-ctx.Done():
			return nil, payload, false
		case msg, ok = <-q.ch:
			if !ok {
				return nil, payload, false
			}
		}
	}
	mayJoin := ctx.Err() == nil &&
		msg.Type == models.MessageTypeUserMessage &&
		unmarshalPayload(msg.Payload, &payload) == nil &&
		payload.Delivery == models.MessageDeliverySteer &&
		payload.ProcessedMessageID != ""
	return &takenMessage{id: q.dispatcher.extractProcessedMessageID(msg), message: msg}, payload, mayJoin
}

func (q *jobQueue) giveBack(messages []models.BaseMessage) {
	if len(messages) == 0 {
		return
	}
	q.dispatcher.mutex.Lock()
	defer q.dispatcher.mutex.Unlock()
	q.dispatcher.givenBack[q.ch] = append(slices.Clone(messages), q.dispatcher.givenBack[q.ch]...)
}

func (q *jobQueue) finish(message models.BaseMessage) {
	q.dispatcher.finishMessage(q.jobID, message)
}

func (q *jobQueue) release(taken takenMessage) {
	if err := q.dispatcher.appState.RemoveQueuedMessage(taken.id); err != nil {
		log.Warn("⚠️ Failed to take message %s off the recovery queue: %v", taken.id, err)
	}
	q.dispatcher.markUnreadAtStop(taken.id)
	q.finish(taken.message)
}

type takenMessage struct {
	id      string
	message models.BaseMessage
}

// turnFeed moves messages from the job's queue into its running turn. A nil feed is a turn that takes none.
type turnFeed struct {
	jobID    string
	queue    steerQueue
	steering *clients.Steering
	prompt   func(models.UserMessagePayload) (string, error)
	done     chan struct{}
	// Written by run until done is closed, and read only after that.
	taken   []takenMessage
	settled []string
}

// feedFrom returns what makes the feed of a turn, or nil when messages wait.
func (mh *MessageHandler) feedFrom(jobID, processedMessageID string, queue steerQueue) func(context.Context) *turnFeed {
	if queue == nil {
		return nil
	}
	return func(ctx context.Context) *turnFeed {
		feed := &turnFeed{
			jobID:  jobID,
			queue:  queue,
			prompt: mh.steeredPrompt,
			done:   make(chan struct{}),
			steering: clients.NewSteering(ctx, func(id string) {
				mh.sendMessageSteered(jobID, id, processedMessageID)
			}),
		}
		go feed.run()
		return feed
	}
}

func (f *turnFeed) run() {
	defer close(f.done)
	select {
	case <-f.steering.Opened():
	case <-f.steering.Context().Done():
		return
	}
	for {
		taken, payload, mayJoin := f.queue.takeSteer(f.steering.Context())
		if taken == nil {
			return
		}
		// Kept with the turn even if it may not join: only the turn's end knows whether a stop came first.
		f.taken = append(f.taken, *taken)
		if !mayJoin {
			return
		}
		prompt, err := f.prompt(payload)
		if err == nil {
			err = f.steering.Deliver(payload.ProcessedMessageID, prompt)
		}
		if err != nil {
			log.Info("⏳ Message %s waits for its own turn of job %s: %v", payload.ProcessedMessageID, f.jobID, err)
			return
		}
		log.Info("↪️ Passed message %s to the running turn of job %s", payload.ProcessedMessageID, f.jobID)
	}
}

// offer gives the turn's coding tool the way in.
func (f *turnFeed) offer(ctx context.Context) context.Context {
	if f == nil {
		return ctx
	}
	return clients.WithSteering(ctx, f.steering)
}

func (f *turnFeed) stop() {
	if f == nil {
		return
	}
	f.steering.Close()
	<-f.done
}

func (f *turnFeed) consumedIDs() []string {
	if f == nil {
		return nil
	}
	return f.steering.ConsumedIDs()
}

func (f *turnFeed) consumedMsAgo() (ids []string, msAgo []int64) {
	if f == nil {
		return nil, nil
	}
	return f.steering.ConsumedMsAgo()
}

func (f *turnFeed) settle(ids []string) {
	if f == nil {
		return
	}
	f.settled = append(f.settled, ids...)
}

// endUnread takes the messages the CLI had not read out of the turn. They are the job's next messages, except after a
// stop: then they are returned, for the caller to release.
func (f *turnFeed) endUnread(stopped bool) (unread []takenMessage) {
	if f == nil {
		return nil
	}
	consumed := f.steering.ConsumedIDs()
	var read []takenMessage
	var waiting []models.BaseMessage
	for _, taken := range f.taken {
		if slices.Contains(consumed, taken.id) {
			read = append(read, taken)
			continue
		}
		unread = append(unread, taken)
		waiting = append(waiting, taken.message)
	}
	f.taken = read
	if stopped {
		return unread
	}
	f.queue.giveBack(waiting)
	return nil
}

// release is for messages a stop kept from being read. The backend ended those sent before it, and offers the others
// again.
func (f *turnFeed) release(unread []takenMessage) {
	for _, taken := range unread {
		log.Info("↩️ Message %s of job %s was not read before the stop, left for the poller", taken.id, f.jobID)
		f.queue.release(taken)
	}
}

// giveBackUnsettled has the messages that did not end with the turn run next, in the order they came.
func (f *turnFeed) giveBackUnsettled() {
	if f == nil {
		return
	}
	var left []models.BaseMessage
	for _, taken := range f.taken {
		if slices.Contains(f.settled, taken.id) {
			f.queue.finish(taken.message)
			continue
		}
		left = append(left, taken.message)
	}
	f.queue.giveBack(left)
}

func (mh *MessageHandler) steeredPrompt(payload models.UserMessagePayload) (string, error) {
	prompt, _, err := mh.formatThreadContext(
		payload.PreviousMessages, payload.Message, payload.Attachments, fmt.Sprintf("job_%s", payload.JobID),
	)
	if err != nil {
		return "", fmt.Errorf("failed to process attachments: %w", err)
	}
	prompt = prependSenderMetadata(prompt, payload.SenderMetadata)
	if mh.turns.usesSlackTools(payload.JobID) {
		prompt = withMessageID(prompt, payload.ProcessedMessageID)
	}
	return prompt, nil
}

func (mh *MessageHandler) sendMessageSteered(jobID, processedMessageID, intoMessageID string) {
	mh.messageSender.QueueMessage("cc_message", models.BaseMessage{
		ID:   core.NewID("msg"),
		Type: models.MessageTypeMessageSteered,
		Payload: models.MessageSteeredPayload{
			JobID:              jobID,
			ProcessedMessageID: processedMessageID,
			IntoMessageID:      intoMessageID,
			SlackTools:         mh.turns.usesSlackTools(jobID),
		},
	})
	log.Info("↪️ Message %s joined the turn of message %s (job %s)", processedMessageID, intoMessageID, jobID)
}
