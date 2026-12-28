package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gammazero/workerpool"

	"nairid/clients"
	"nairid/core"
	"nairid/models"
	"nairid/services"
)

// steerableAgent holds each turn until the test ends it, and lets the turn take messages.
type steerableAgent struct {
	stoppableAgent
	turns chan *heldTurn
	deaf  bool // a CLI that cannot take messages
}

type heldTurn struct {
	prompt    string
	ctx       context.Context
	steering  *clients.Steering
	delivered chan string
	end       chan error
}

func (a *steerableAgent) hold(ctx context.Context, prompt string) (*services.CLIAgentResult, error) {
	turn := &heldTurn{
		prompt: prompt, ctx: ctx, steering: clients.SteeringFrom(ctx),
		delivered: make(chan string, 100), end: make(chan error, 1),
	}
	if turn.steering != nil && !a.deaf {
		turn.steering.Open(func(id, prompt string) error {
			turn.delivered <- id + ": " + prompt
			return nil
		})
	}
	a.turns <- turn
	select {
	case err := <-turn.end:
		if err != nil {
			return nil, err
		}
		return &services.CLIAgentResult{Output: "done", SessionID: "session-1"}, nil
	case <-ctx.Done():
		return nil, &core.ErrTurnStopped{SessionID: "session-1"}
	}
}

func (a *steerableAgent) StartNewConversationWithProgress(
	ctx context.Context, prompt, _, _, _ string, _ time.Duration, _ string, _ services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	return a.hold(ctx, prompt)
}

func (a *steerableAgent) ContinueConversationWithProgress(
	ctx context.Context, _, prompt, _, _, _ string, _ time.Duration, _ string, _ services.ProgressEmitter,
) (*services.CLIAgentResult, error) {
	return a.hold(ctx, prompt)
}

type steerFixture struct {
	t          *testing.T
	agent      *steerableAgent
	handler    *MessageHandler
	box        *outbox
	dispatcher *JobDispatcher
}

func newSteerFixture(t *testing.T) *steerFixture {
	t.Helper()
	agent := &steerableAgent{turns: make(chan *heldTurn, 10)}
	handler, box := handlerWithOutbox(t, agent, nil)
	pool := workerpool.New(2)
	dispatcher := NewJobDispatcher(handler, pool, handler.appState)
	t.Cleanup(func() {
		dispatcher.EvictJob("j1")
		pool.StopWait()
	})
	return &steerFixture{t: t, agent: agent, handler: handler, box: box, dispatcher: dispatcher}
}

func (f *steerFixture) nextTurn() *heldTurn {
	f.t.Helper()
	select {
	case turn := <-f.agent.turns:
		return turn
	case <-time.After(5 * time.Second):
		f.t.Fatal("no turn started")
		return nil
	}
}

func (f *steerFixture) delivered(turn *heldTurn, want string) {
	f.t.Helper()
	select {
	case got := <-turn.delivered:
		if got != want {
			f.t.Fatalf("delivered %q, want %q", got, want)
		}
	case <-time.After(5 * time.Second):
		f.t.Fatalf("%q was not delivered", want)
	}
}

// answers waits for n replies and returns the messages each one answers.
func (f *steerFixture) answers(n int) [][]string {
	f.t.Helper()
	return f.outcomes(n, models.MessageTypeAssistantMessage)
}

func (f *steerFixture) outcomes(n int, messageType string) [][]string {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(f.box.ofType(messageType)) < n {
		if time.Now().After(deadline) {
			f.t.Fatalf("%d %s, want %d", len(f.box.ofType(messageType)), messageType, n)
		}
		time.Sleep(5 * time.Millisecond)
	}
	var all [][]string
	for _, msg := range f.box.ofType(messageType) {
		switch p := msg.Payload.(type) {
		case models.AssistantMessagePayload:
			all = append(all, append([]string{p.ProcessedMessageID}, p.SteeredMessageIDs...))
		case models.SystemMessagePayload:
			all = append(all, append([]string{p.ProcessedMessageID}, p.SteeredMessageIDs...))
		case models.TurnStoppedPayload:
			all = append(all, append([]string{p.ProcessedMessageID}, p.SteeredMessageIDs...))
		}
	}
	return all
}

func (f *steerFixture) idle() {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for f.dispatcher.PendingMessages() > 0 {
		if time.Now().After(deadline) {
			f.t.Fatalf("%d messages are still held as pending", f.dispatcher.PendingMessages())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// released: nothing here holds the message, and it runs if the backend offers it again.
func (f *steerFixture) released(id string) {
	f.t.Helper()
	if f.dispatcher.IsMessageDone(id) || f.dispatcher.IsMessageInFlight(id) {
		f.t.Errorf("%s is still done or in flight here, so its redelivery would not run", id)
	}
}

func steerableStart(id string) models.BaseMessage {
	msg := startMessage(id)
	payload := msg.Payload.(models.StartConversationPayload)
	payload.AcceptsSteering = true
	msg.Payload = payload
	return msg
}

func reply(id, delivery string) models.BaseMessage {
	msg := replyMessage(id)
	payload := msg.Payload.(models.UserMessagePayload)
	payload.Message, payload.Delivery, payload.AcceptsSteering = "text "+id, delivery, true
	msg.Payload = payload
	return msg
}

func same(got, want [][]string) bool { return slices.EqualFunc(got, want, slices.Equal[[]string]) }

func TestAMessageJoinsTheRunningTurnAndIsAnsweredWithIt(t *testing.T) {
	f := newSteerFixture(t)
	f.dispatcher.Dispatch(steerableStart("0"))
	turn := f.nextTurn()
	f.dispatcher.Dispatch(reply("1", "steer"))
	f.delivered(turn, "cmsg_1: text 1")
	turn.steering.MarkConsumed("cmsg_1")
	turn.end <- nil

	if got, want := f.answers(1), [][]string{{"cmsg_0", "cmsg_1"}}; !same(got, want) {
		t.Errorf("answers = %q, want %q", got, want)
	}
	steered := waitFor(t, f.box, models.MessageTypeMessageSteered)
	want := models.MessageSteeredPayload{JobID: "j1", ProcessedMessageID: "cmsg_1", IntoMessageID: "cmsg_0"}
	if len(steered) != 1 || steered[0].Payload != want {
		t.Errorf("message_steered = %+v, want %+v", steered, want)
	}
	f.idle()
	if !f.dispatcher.IsMessageDone("cmsg_1") || f.dispatcher.IsMessageInFlight("cmsg_1") {
		t.Error("the message that joined is not done, so a redelivery would run it again")
	}
	if len(f.agent.turns) != 0 {
		t.Error("the message that joined also got a turn of its own")
	}
}

// What the CLI did not read runs next, before what came after it.
func TestAMessageTheTurnDidNotReadRunsNextInOrder(t *testing.T) {
	f := newSteerFixture(t)
	f.dispatcher.Dispatch(steerableStart("0"))
	turn := f.nextTurn()
	f.dispatcher.Dispatch(reply("1", "steer"))
	f.dispatcher.Dispatch(reply("2", ""))
	f.dispatcher.Dispatch(reply("3", "steer"))
	f.delivered(turn, "cmsg_1: text 1")
	turn.end <- nil

	f.nextTurn().end <- nil
	second := f.nextTurn()
	f.delivered(second, "cmsg_3: text 3")
	second.steering.MarkConsumed("cmsg_3")
	second.end <- nil
	if got, want := f.answers(3), [][]string{{"cmsg_0"}, {"cmsg_1"}, {"cmsg_2", "cmsg_3"}}; !same(got, want) {
		t.Errorf("answers = %q, want %q", got, want)
	}
	f.idle()
}

func TestMessagesWaitWhenTheAgentQueuesOrItsCLICannotTakeThem(t *testing.T) {
	for _, tt := range []struct {
		name    string
		deaf    bool
		start   models.BaseMessage
		message models.BaseMessage
	}{
		{"the agent queues", false, startMessage("0"), reply("1", "steer")},
		{"the CLI takes none", true, steerableStart("0"), reply("1", "steer")},
		{"the message waits", false, steerableStart("0"), reply("1", "")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newSteerFixture(t)
			f.agent.deaf = tt.deaf
			f.dispatcher.Dispatch(tt.start)
			turn := f.nextTurn()
			f.dispatcher.Dispatch(tt.message)
			select {
			case got := <-turn.delivered:
				t.Fatalf("%q joined the turn", got)
			case <-time.After(50 * time.Millisecond):
			}
			turn.end <- nil
			f.nextTurn().end <- nil
			if got, want := f.answers(2), [][]string{{"cmsg_0"}, {"cmsg_1"}}; !same(got, want) {
				t.Errorf("answers = %q, want %q", got, want)
			}
			f.idle()
		})
	}
}

func TestAStopEndsWhatTheTurnReadAndReleasesTheRest(t *testing.T) {
	f := newSteerFixture(t)
	f.dispatcher.Dispatch(steerableStart("0"))
	turn := f.nextTurn()
	f.dispatcher.Dispatch(reply("1", "steer"))
	f.delivered(turn, "cmsg_1: text 1")
	turn.steering.MarkConsumed("cmsg_1")
	f.dispatcher.Dispatch(reply("2", "steer"))
	f.delivered(turn, "cmsg_2: text 2")
	f.handler.stopTurn("j1", "U1", "")

	if got, want := f.outcomes(1, models.MessageTypeTurnStopped), [][]string{{"cmsg_0", "cmsg_1"}}; !same(got, want) {
		t.Errorf("stopped = %q, want %q", got, want)
	}
	f.idle()
	f.released("cmsg_2")
	if len(f.agent.turns) != 0 {
		t.Error("a stopped message ran again")
	}
}

func TestAFailedTurnFailsOnlyTheMessagesItRead(t *testing.T) {
	f := newSteerFixture(t)
	f.dispatcher.Dispatch(steerableStart("0"))
	turn := f.nextTurn()
	f.dispatcher.Dispatch(reply("1", "steer"))
	f.delivered(turn, "cmsg_1: text 1")
	turn.steering.MarkConsumed("cmsg_1")
	f.dispatcher.Dispatch(reply("2", "steer"))
	f.delivered(turn, "cmsg_2: text 2")
	turn.end <- errors.New("boom")

	if got, want := f.outcomes(1, models.MessageTypeSystemMessage), [][]string{{"cmsg_0", "cmsg_1"}}; !same(got, want) {
		t.Errorf("failed = %q, want %q", got, want)
	}
	f.nextTurn().end <- nil
	if got, want := f.answers(1), [][]string{{"cmsg_2"}}; !same(got, want) {
		t.Errorf("answers = %q, want %q", got, want)
	}
	f.idle()
}

func TestATurnThatFailsOnALateMessageStillRepliesToTheOneItAnswered(t *testing.T) {
	f := newSteerFixture(t)
	f.dispatcher.Dispatch(steerableStart("0"))
	turn := f.nextTurn()
	for _, id := range []string{"1", "2"} {
		f.dispatcher.Dispatch(reply(id, "steer"))
		f.delivered(turn, "cmsg_"+id+": text "+id)
		turn.steering.MarkConsumed("cmsg_" + id)
	}
	turn.end <- &core.ErrPartlyAnswered{Answer: "answer A", Answered: []int{0, 1}, Err: errors.New("boom")}

	if got, want := f.outcomes(1, models.MessageTypeSystemMessage), [][]string{{"cmsg_2"}}; !same(got, want) {
		t.Errorf("failed = %q, want %q", got, want)
	}
	if got, want := f.answers(1), [][]string{{"cmsg_0", "cmsg_1"}}; !same(got, want) {
		t.Errorf("answers = %q, want %q", got, want)
	}
	f.box.mu.Lock()
	var order []string
	for _, msg := range f.box.messages {
		if msg.Type == models.MessageTypeAssistantMessage || msg.Type == models.MessageTypeSystemMessage {
			order = append(order, msg.Type)
		}
	}
	f.box.mu.Unlock()
	if want := []string{models.MessageTypeAssistantMessage, models.MessageTypeSystemMessage}; !slices.Equal(order, want) {
		t.Errorf("sent %q, want %q", order, want)
	}
	answer := f.box.ofType(models.MessageTypeAssistantMessage)[0].Payload.(models.AssistantMessagePayload)
	failure := f.box.ofType(models.MessageTypeSystemMessage)[0].Payload.(models.SystemMessagePayload)
	if answer.Message != "answer A" || strings.Contains(failure.Message, "answer A") {
		t.Errorf("answer = %q, error = %q", answer.Message, failure.Message)
	}
	f.idle()
	for _, id := range []string{"cmsg_0", "cmsg_1", "cmsg_2"} {
		if !f.dispatcher.IsMessageDone(id) {
			t.Errorf("%s is not done, so a redelivery would run it again", id)
		}
	}
}

// The turn answered normally, and the stop came while it was saving its work.
func TestAStopAfterTheAnswerReleasesAMessageTheTurnDidNotRead(t *testing.T) {
	f := newSteerFixture(t)
	shortened := turnEndPause
	turnEndPause = 500 * time.Millisecond
	t.Cleanup(func() { turnEndPause = shortened })
	f.dispatcher.Dispatch(steerableStart("0"))
	turn := f.nextTurn()
	f.dispatcher.Dispatch(reply("1", "steer"))
	f.delivered(turn, "cmsg_1: text 1")
	turn.end <- nil
	f.answers(1)
	f.handler.stopTurn("j1", "U1", "")

	f.outcomes(1, models.MessageTypeTurnStopped)
	f.idle()
	if len(f.agent.turns) != 0 {
		t.Error("a message sent before the stop ran after it")
	}
	f.released("cmsg_1")
}

// The dispatcher hands a message to the waiting feed, and the stop comes before the feed looks at it.
func TestAStopWhileAMessageIsBeingHandedOverKeepsItFromRunning(t *testing.T) {
	f := newSteerFixture(t)
	ch := make(chan models.BaseMessage, 1)
	queue := &jobQueue{dispatcher: f.dispatcher, jobID: "j1", ch: ch}
	f.dispatcher.activeJobs["j1"] = ch
	f.dispatcher.Dispatch(reply("1", "steer"))
	ctx, stop := context.WithCancel(context.Background())
	feed := &turnFeed{jobID: "j1", queue: &stoppedInHandover{jobQueue: queue, stop: stop},
		done: make(chan struct{}), steering: clients.NewSteering(ctx, func(string) {})}
	turn := &runningTurn{ctx: ctx, cancel: stop, feed: feed}
	feed.steering.Open(func(string, string) error { return errors.New("the turn is over") })
	feed.prompt = f.handler.steeredPrompt
	feed.run()

	stopped, unread := f.handler.turns.End("j1", turn)
	if !stopped || len(unread) != 1 {
		t.Fatalf("stopped = %v with %d unread messages, want the one handed over", stopped, len(unread))
	}
	feed.release(unread)
	feed.giveBackUnsettled()
	if _, waiting := f.dispatcher.takeGivenBack(ch); waiting {
		t.Error("the stopped message is back in the queue and would run")
	}
	f.released("cmsg_1")
	f.idle()
}

type stoppedInHandover struct {
	*jobQueue
	stop context.CancelFunc
}

func (q *stoppedInHandover) takeSteer(ctx context.Context) (*takenMessage, models.UserMessagePayload, bool) {
	taken, payload, _ := q.jobQueue.takeSteer(ctx)
	q.stop()
	return taken, payload, false
}

// The backend offers only messages its stop did not end, so a missed stop must not cost a newer steered reply.
func TestAPolledStopRunsASteeredReplySentAfterThePress(t *testing.T) {
	f := newSteerFixture(t)
	f.handler.SetJobEvictor(f.dispatcher)
	f.dispatcher.Dispatch(steerableStart("0"))
	turn := f.nextTurn()
	f.dispatcher.Dispatch(reply("9", "steer"))
	f.delivered(turn, "cmsg_9: text 9")

	newer, err := json.Marshal(reply("9", "steer").Payload)
	if err != nil {
		t.Fatal(err)
	}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/ack") {
			return
		}
		_ = json.NewEncoder(w).Encode(clients.AgentJobsResponse{Jobs: []clients.AgentJob{{
			ID: "j1", Mode: "ask", StopRequested: true, StopRequestedBy: "U1", StopRequestedAt: "2026-10-23T10:00:00.000000Z",
			Messages: []clients.AgentJobMessage{{ID: "msg_9", Type: models.MessageTypeUserMessage, Payload: newer}},
		}}})
	}))
	defer backend.Close()
	poller := NewMessagePoller(clients.NewAgentsApiClient("k", backend.URL, "agent"), f.dispatcher, f.handler, f.handler.appState, time.Hour)
	poller.pollAndDispatch()
	if got, want := f.outcomes(1, models.MessageTypeTurnStopped), [][]string{{"cmsg_0"}}; !same(got, want) {
		t.Errorf("stopped = %q, want %q", got, want)
	}
	f.idle()
	poller.pollAndDispatch()

	f.nextTurn().end <- nil
	if got, want := f.answers(1), [][]string{{"cmsg_9"}}; !same(got, want) {
		t.Errorf("answers = %q, want %q", got, want)
	}
}

// The poll left before the stop, so it still lists what the stop ended.
func TestAPollSentBeforeTheStopDoesNotRunAMessageItEnded(t *testing.T) {
	f := newSteerFixture(t)
	f.handler.SetJobEvictor(f.dispatcher)
	f.dispatcher.Dispatch(steerableStart("0"))
	turn := f.nextTurn()
	f.dispatcher.Dispatch(reply("1", "steer"))
	f.delivered(turn, "cmsg_1: text 1")
	listed, err := json.Marshal(reply("1", "steer").Payload)
	if err != nil {
		t.Fatal(err)
	}
	polled, answer := make(chan struct{}), make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/ack") {
			return
		}
		close(polled)
		<-answer
		_ = json.NewEncoder(w).Encode(clients.AgentJobsResponse{Jobs: []clients.AgentJob{{ID: "j1", Mode: "ask",
			Messages: []clients.AgentJobMessage{{ID: "msg_1", Type: models.MessageTypeUserMessage, Payload: listed}},
		}}})
	}))
	defer backend.Close()
	poller := NewMessagePoller(clients.NewAgentsApiClient("k", backend.URL, "agent"), f.dispatcher, f.handler, f.handler.appState, time.Hour)
	done := make(chan struct{})
	go func() {
		defer close(done)
		poller.pollAndDispatch()
	}()
	<-polled
	f.handler.stopTurn("j1", "U1", "")
	f.idle()
	close(answer)
	<-done

	f.released("cmsg_1")
	if pending := f.dispatcher.PendingMessages(); pending != 0 || len(f.agent.turns) != 0 {
		t.Errorf("the stopped message ran again: %d pending, %d turns", pending, len(f.agent.turns))
	}
}

// A restart may come while the first message's ack is on its way.
func TestAFailedTurnRecordsAllItsMessagesBeforeItAcksOne(t *testing.T) {
	f := newSteerFixture(t)
	f.dispatcher.Dispatch(steerableStart("0"))
	turn := f.nextTurn()
	f.dispatcher.Dispatch(reply("1", "steer"))
	f.delivered(turn, "cmsg_1: text 1")
	turn.steering.MarkConsumed("cmsg_1")

	acking, release := make(chan struct{}, 2), make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		acking <- struct{}{}
		<-release
	}))
	defer backend.Close()
	defer close(release)
	f.handler.agentsApiClient = clients.NewAgentsApiClient("test-key", backend.URL, "agent")
	turn.end <- errors.New("boom")
	select {
	case <-acking:
	case <-time.After(5 * time.Second):
		t.Fatal("nothing was acked")
	}
	for _, id := range []string{"cmsg_0", "cmsg_1"} {
		if !f.dispatcher.IsMessageDone(id) {
			t.Errorf("%s is not done yet, so a restart now would run it again", id)
		}
	}
}

// Messages keep coming while turns begin and end: each is answered exactly once.
func TestNoSteeredMessageIsLostOrAnsweredTwice(t *testing.T) {
	f := newSteerFixture(t)
	const count = 60
	stop := make(chan struct{})
	var worker sync.WaitGroup
	worker.Add(1)
	go func() {
		defer worker.Done()
		for {
			select {
			case <-stop:
				return
			case turn := <-f.agent.turns:
				for range 2 {
					select {
					case got := <-turn.delivered:
						turn.steering.MarkConsumed(got[:len("cmsg_00")])
					case <-time.After(2 * time.Millisecond):
					}
				}
				turn.end <- nil
			}
		}
	}()
	ids := map[string]int{}
	f.dispatcher.Dispatch(steerableStart("00"))
	for i := 1; i < count; i++ {
		f.dispatcher.Dispatch(reply(string([]byte{byte('0' + i/10), byte('0' + i%10)}), "steer"))
		time.Sleep(time.Duration(i%4) * time.Millisecond)
	}
	f.idle()
	close(stop)
	worker.Wait()
	f.box.flush()
	for _, answered := range f.answers(1) {
		for _, id := range answered {
			ids[id]++
		}
	}
	if len(ids) != count {
		t.Errorf("%d messages answered, want %d", len(ids), count)
	}
	for id, times := range ids {
		if times != 1 {
			t.Errorf("%s answered %d times", id, times)
		}
	}
}
