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
	// takeSteer waits for the next message and takes it if it may join the turn. False ends the taking:
	// ctx ended, the queue closed, or the next message waits, and so does everything behind it.
	takeSteer(ctx context.Context) (models.BaseMessage, models.UserMessagePayload, bool)
	// giveBack puts taken messages back in front, to run as turns of their own.
	giveBack(messages []models.BaseMessage)
	// finish ends a message whose turn is over.
	finish(message models.BaseMessage)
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

func (q *jobQueue) takeSteer(ctx context.Context) (models.BaseMessage, models.UserMessagePayload, bool) {
	var payload models.UserMessagePayload
	if ctx.Err() != nil {
		return models.BaseMessage{}, payload, false
	}
	msg, ok := q.dispatcher.takeGivenBack(q.ch)
	if !ok {
		select {
		case <-ctx.Done():
			return models.BaseMessage{}, payload, false
		case msg, ok = <-q.ch:
			if !ok {
				return models.BaseMessage{}, payload, false
			}
		}
	}
	mayJoin := ctx.Err() == nil &&
		msg.Type == models.MessageTypeUserMessage &&
		unmarshalPayload(msg.Payload, &payload) == nil &&
		payload.Delivery == models.MessageDeliverySteer &&
		payload.ProcessedMessageID != ""
	if !mayJoin {
		q.giveBack([]models.BaseMessage{msg})
		return models.BaseMessage{}, payload, false
	}
	return msg, payload, true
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
		message, payload, ok := f.queue.takeSteer(f.steering.Context())
		if !ok {
			return
		}
		f.taken = append(f.taken, takenMessage{id: payload.ProcessedMessageID, message: message})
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

func (f *turnFeed) takenIDs() []string {
	if f == nil {
		return nil
	}
	var ids []string
	for _, taken := range f.taken {
		ids = append(ids, taken.id)
	}
	return ids
}

func (f *turnFeed) settle(ids []string) {
	if f == nil {
		return
	}
	f.settled = append(f.settled, ids...)
}

// endUnread decides what becomes of the messages the CLI had not read when the turn ended. After a stop they end
// here: the backend ended them when it was pressed. Otherwise they are the job's next messages.
func (f *turnFeed) endUnread(stopped bool) (dropped []string) {
	if f == nil {
		return nil
	}
	consumed := f.steering.ConsumedIDs()
	var kept []takenMessage
	var unread []models.BaseMessage
	for _, taken := range f.taken {
		if stopped || slices.Contains(consumed, taken.id) {
			kept = append(kept, taken)
		}
		if slices.Contains(consumed, taken.id) {
			continue
		}
		unread = append(unread, taken.message)
		dropped = append(dropped, taken.id)
	}
	if stopped {
		return dropped
	}
	f.taken = kept
	f.queue.giveBack(unread)
	return nil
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
	return prependSenderMetadata(prompt, payload.SenderMetadata), nil
}

func (mh *MessageHandler) sendMessageSteered(jobID, processedMessageID, intoMessageID string) {
	mh.messageSender.QueueMessage("cc_message", models.BaseMessage{
		ID:   core.NewID("msg"),
		Type: models.MessageTypeMessageSteered,
		Payload: models.MessageSteeredPayload{
			JobID:              jobID,
			ProcessedMessageID: processedMessageID,
			IntoMessageID:      intoMessageID,
		},
	})
	log.Info("↪️ Message %s joined the turn of message %s (job %s)", processedMessageID, intoMessageID, jobID)
}
