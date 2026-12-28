package opencode

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"nairid/clients"
	"nairid/clients/agentcmd"
	"nairid/core/log"
)

// minOpenCodeForSteering is the oldest OpenCode tested to take messages through its server while it works.
var minOpenCodeForSteering = [3]int{1, 19, 6}

// Variables so tests can shorten the waits.
var (
	serverStartTimeout = 60 * time.Second
	// unreadGrace is how long a message may stay unread once the session is idle, before it is taken out again.
	unreadGrace = 5 * time.Second
	// idleGrace is how long the server may take to report the end of a turn it has already answered, before it is asked.
	idleGrace = 30 * time.Second
	// settleTimeout bounds the requests that end a turn.
	settleTimeout = 5 * time.Second
	settlePoll    = 200 * time.Millisecond
	// lastEventsTimeout is how long the events of a server that ended may take to arrive.
	lastEventsTimeout = time.Second
)

var (
	steeringOnce   sync.Once
	steeringCached bool

	openCodeVersionLine = regexp.MustCompile(`(?m)^(\d+)\.(\d+)\.(\d+)(-\S+)?\s*$`)
	listeningLine       = regexp.MustCompile(`server listening on (http://\S+)`)
)

// openCodeTakesSteering leaves v2 out: its server and API are different ones.
func openCodeTakesSteering(ctx context.Context) bool {
	steeringOnce.Do(func() {
		steeringCached = clients.CLIVersionAtLeast(ctx, "OpenCode", clients.CLIVersionProbe("opencode"), openCodeVersionLine, minOpenCodeForSteering) &&
			!opencodeSupportsStandalone()
		if !steeringCached {
			log.Info("This OpenCode version is not known to take messages during a turn, so they wait for it to end")
		}
	})
	return steeringCached
}

// runSteerable runs one turn on an OpenCode server of its own, which ends with the turn. ran is false when
// messages can't join this turn or the server never got the prompt, so `opencode run` can still run it.
func runSteerable(
	ctx context.Context, sessionID, prompt string, options *clients.OpenCodeOptions, onLine clients.ProgressCallback,
) (output string, ran bool, err error) {
	steering := clients.SteeringFrom(ctx)
	if steering == nil || !openCodeTakesSteering(ctx) {
		return "", false, nil
	}

	timeout := options.RunTimeout()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	password := rand.Text()
	// Not ended by ctx: a stopped turn first takes its unread messages out of the session.
	serverCtx, stopServer := context.WithCancel(context.WithoutCancel(ctx))
	defer stopServer()
	cmd := clients.BuildAgentCommandWithEnv(serverCtx,
		[]string{"OPENCODE_SERVER_USERNAME=opencode", "OPENCODE_SERVER_PASSWORD=" + password},
		"opencode", "serve", "--hostname", "127.0.0.1", "--port", "0", "--mdns=false")
	if options != nil && options.WorkDir != "" {
		cmd.Dir = options.WorkDir
	}

	turn := newServerTurn(steering, sessionID, prompt, options, onLine)
	turn.api.password = password
	listening := make(chan string, 1)
	exited := make(chan struct{})
	var said string
	var serverErr error
	log.Info("Running OpenCode server (timeout: %s)", timeout)
	go func() {
		defer close(exited)
		said, serverErr = clients.RunCommandStreamingFrom(cmd, nil, func(line []byte) {
			if m := listeningLine.FindSubmatch(line); m != nil {
				select {
				case listening <- string(m[1]):
				default:
				}
			}
		})
	}()

	turn.exited = exited
	turnErr := turn.run(ctx, listening)
	steering.Close()
	stopServer()
	<-exited

	var commandErr *clients.CommandError
	if errors.As(serverErr, &commandErr) {
		said = commandErr.Output
	}
	if turnErr == nil {
		log.Info("📋 Completed successfully - OpenCode server finished its turn")
		return strings.TrimSpace(turn.output.String()), true, nil
	}
	stoppedForShutdown := errors.Is(serverErr, clients.ErrStoppedForShutdown)
	if stoppedForShutdown || errors.Is(turnErr, errServerEnded) && serverErr != nil {
		turnErr = serverErr
		if commandErr != nil {
			turnErr = commandErr.Err
		}
	}
	if !turn.prompted && ctx.Err() == nil && !stoppedForShutdown {
		log.Warn("⚠️ OpenCode server did not take the prompt, using opencode run: %v", turnErr)
		return "", false, nil
	}
	// What the server printed explains only its own failure.
	if errors.Is(serverErr, turnErr) {
		turn.output.WriteString(said)
	}
	output = turn.output.String()
	failed := func(output string) error {
		return agentcmd.WrapError(ctx, &clients.CommandError{Err: turnErr, Output: output}, "OpenCode", timeout)
	}
	if stoppedForShutdown {
		return "", true, failed(output)
	}
	answered := turn.answeredPlaces()
	turn.failUnsettled()
	if len(answered) == 0 || ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", true, failed(output)
	}
	// A timeout is told without its output, which names the session to go on with.
	rest := output[turn.answerEnd:]
	if ctx.Err() != nil {
		rest = output
	}
	return "", true, &clients.PartlyAnswered{Output: output[:turn.answerEnd], Answered: answered, Err: failed(rest)}
}

var (
	errServerEnded = errors.New("the OpenCode server ended before its turn did")
	errEventsEnded = errors.New("the OpenCode server stopped reporting its turn")
	errCutOff      = errors.New("the OpenCode turn ended before it had answered every message")
)

// serverTurn runs one turn on a server, and retells it in the lines `opencode run --format json` prints.
type serverTurn struct {
	steering *clients.Steering
	api      *serverAPI
	prompt   string
	model    string
	variant  string
	onLine   clients.ProgressCallback
	promptID string
	running  chan struct{} // closed once the session works on the prompt
	exited   <-chan struct{}

	// Used only by the goroutine of run.
	sessionID string
	sessions  map[string]bool // the turn's session and its subagents'
	prompted  bool            // the server may have acted on the prompt
	answered  bool            // the request with the prompt has returned
	idle      bool
	problem   string
	output    strings.Builder
	told      map[string]bool // the parts already in output
	hasPrompt bool            // the session holds the prompt
	eventsCut bool            // events are missing, so only the session knows the rest
	// answeredTo is the newest message with a complete answer, and answerEnd is where that answer ends in output.
	answeredTo string
	answerEnd  int
	readIDs    []string // OpenCode's IDs of the messages read, in that order

	mu     sync.Mutex
	closed bool
	sent   []*steeredMessage
	outbox chan *steeredMessage
}

// steeredMessage is a message handed to the server that no step of the turn has read yet.
type steeredMessage struct {
	id        string // nairid's
	messageID string // OpenCode's
	prompt    string
	attempted bool // the server may have it
	stored    chan struct{}
}

func (m *steeredMessage) isStored() bool {
	select {
	case <-m.stored:
		return true
	default:
		return false
	}
}

func newServerTurn(
	steering *clients.Steering, sessionID, prompt string, options *clients.OpenCodeOptions, onLine clients.ProgressCallback,
) *serverTurn {
	return &serverTurn{
		steering: steering, api: newServerAPI(), sessionID: sessionID, prompt: prompt,
		model: modelFromOptions(options), variant: effortFromOptions(options), onLine: onLine,
		sessions: map[string]bool{}, outbox: make(chan *steeredMessage, 64),
		promptID: newMessageID(time.Now()), running: make(chan struct{}), told: map[string]bool{},
	}
}

func (t *serverTurn) run(ctx context.Context, listening <-chan string) error {
	select {
	case t.api.base = <-listening:
	case <-t.exited:
		return errServerEnded
	case <-time.After(serverStartTimeout):
		return errors.New("the OpenCode server did not start in time")
	case <-ctx.Done():
		return ctx.Err()
	}

	// Outlives a stop, so the server can still be told about it.
	apiCtx, endAPI := context.WithCancel(context.WithoutCancel(ctx))
	var asking sync.WaitGroup
	defer func() {
		endAPI()
		asking.Wait()
	}()
	startCtx, cancelStart := context.WithTimeout(ctx, serverStartTimeout)
	defer cancelStart()
	started := context.AfterFunc(startCtx, endAPI)
	events, err := t.api.events(apiCtx)
	if err != nil {
		return err
	}
	if err := t.openSession(apiCtx); err != nil {
		return err
	}
	if !started() {
		return startCtx.Err()
	}

	t.prompted = true
	answer := make(chan error, 1)
	asking.Go(func() {
		answer <- t.api.call(apiCtx, http.MethodPost, t.path("/message"), t.promptBody(t.promptID, t.prompt), nil)
	})
	asking.Go(func() { t.sendSteered(apiCtx) })
	t.steering.Open(t.deliver)
	err = t.follow(ctx, events, answer)
	if errors.Is(err, errServerEnded) && t.answeredBeforeExit(events) {
		return nil
	}
	return err
}

// answeredBeforeExit reads what the server said last, which can still wait here when its exit is seen.
func (t *serverTurn) answeredBeforeExit(events <-chan serverEvent) bool {
	timeout := time.After(lastEventsTimeout)
	for {
		select {
		case event, ok := <-events:
			if !ok {
				return t.problem == "" && len(t.attempted()) == 0 && t.answeredAll()
			}
			t.read(event)
		case <-timeout:
			return false
		}
	}
}

// openSession refuses what `opencode run` refuses, since nobody is there to answer.
func (t *serverTurn) openSession(ctx context.Context) error {
	var session struct {
		ID string `json:"id"`
	}
	method, path := http.MethodGet, "/session/"+url.PathEscape(t.sessionID)
	var body any
	if t.sessionID == "" {
		deny := func(permission string) map[string]string {
			return map[string]string{"permission": permission, "pattern": "*", "action": "deny"}
		}
		method, path = http.MethodPost, "/session"
		body = map[string]any{"permission": []any{deny("question"), deny("plan_enter"), deny("plan_exit")}}
	}
	if err := t.api.call(ctx, method, path, body, &session); err != nil {
		return fmt.Errorf("failed to open the OpenCode session: %w", err)
	}
	if session.ID == "" {
		return errors.New("the OpenCode server named no session")
	}
	t.sessionID = session.ID
	t.sessions[session.ID] = true
	return nil
}

// follow retells events until the session is idle with nothing left unread.
func (t *serverTurn) follow(ctx context.Context, events <-chan serverEvent, answer <-chan error) error {
	var idleTimeout <-chan time.Time
	for {
		if t.answered && t.idle && t.closeIfSettled() {
			return t.failure()
		}
		select {
		case event, ok := <-events:
			if !ok {
				t.eventsCut = true
				return t.cutShort(errEventsEnded)
			}
			wasIdle := t.idle
			t.read(event)
			if !t.answered {
				continue
			}
			if t.idle && !wasIdle {
				idleTimeout = time.After(unreadGrace)
			}
			if wasIdle && !t.idle {
				idleTimeout = nil
			}
		case err := <-answer:
			answer = nil
			t.answered = true
			if err != nil && t.problem == "" {
				// The request fails a moment before the exit of a server that died is seen.
				cut := t.cutShort(err)
				if cut == nil || errors.Is(cut, errServerEnded) {
					return cut
				}
				t.fail(err)
				return t.failure()
			}
			t.markRunning()
			idleTimeout = time.After(idleGrace)
			if t.idle {
				idleTimeout = time.After(unreadGrace)
			}
		case <-idleTimeout:
			// A message that arrived as the turn ended can have started the session again.
			busy, err := t.isBusy(ctx)
			if err != nil {
				return t.cutShort(err)
			}
			if t.idle && !busy {
				return cmp.Or(t.failure(), t.settle())
			}
			t.idle = !busy
			idleTimeout = time.After(idleGrace)
		case <-t.exited:
			t.eventsCut = true
			return errServerEnded
		case <-ctx.Done():
			_ = t.settle()
			return ctx.Err()
		}
	}
}

// cutShort ends a turn that can't be followed any more. The session still knows what was read and answered.
func (t *serverTurn) cutShort(err error) error {
	settleErr := t.settle()
	select {
	case <-t.exited:
		return errServerEnded
	default:
	}
	if settleErr == nil && t.problem == "" && t.answeredAll() {
		return nil
	}
	return cmp.Or(t.failure(), err)
}

func (t *serverTurn) isBusy(ctx context.Context) (bool, error) {
	var statuses map[string]struct {
		Type string `json:"type"`
	}
	if err := t.api.call(ctx, http.MethodGet, "/session/status", nil, &statuses); err != nil {
		return false, err
	}
	status, listed := statuses[t.sessionID]
	return listed && status.Type != "idle", nil
}

func (t *serverTurn) failure() error {
	if t.problem != "" {
		return errors.New(t.problem)
	}
	return nil
}

func (t *serverTurn) path(rest string) string {
	return "/session/" + url.PathEscape(t.sessionID) + rest
}

func (t *serverTurn) promptBody(messageID, text string) map[string]any {
	body := map[string]any{"messageID": messageID, "agent": "build", "parts": []any{map[string]string{"type": "text", "text": text}}}
	if provider, model, ok := strings.Cut(t.model, "/"); ok {
		body["model"] = map[string]string{"providerID": provider, "modelID": model}
	}
	if t.variant != "" {
		body["variant"] = t.variant
	}
	return body
}

func (t *serverTurn) deliver(id, prompt string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return clients.ErrSteeringClosed
	}
	message := &steeredMessage{id: id, messageID: newMessageID(time.Now()), prompt: prompt, stored: make(chan struct{})}
	select {
	case t.outbox <- message:
		t.sent = append(t.sent, message)
		return nil
	default:
		return clients.ErrSteeringClosed
	}
}

// sendSteered sends one message at a time and none before the prompt, so the session keeps them in order. After one
// that the session never gets, the rest wait for the next turn.
func (t *serverTurn) sendSteered(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-t.running:
	}
	for {
		select {
		case <-ctx.Done():
			return
		case message := <-t.outbox:
			if !t.attempt(message) {
				return
			}
			if err := t.api.call(ctx, http.MethodPost, t.path("/prompt_async"), t.promptBody(message.messageID, message.prompt), nil); err != nil {
				log.Warn("⚠️ Could not pass a message to OpenCode, so later ones wait: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-message.stored:
			}
		}
	}
}

func (t *serverTurn) attempt(message *steeredMessage) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	message.attempted = !t.closed
	return message.attempted
}

// closeIfSettled lets no more messages in once none is left that the turn could still read.
func (t *serverTurn) closeIfSettled() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, message := range t.sent {
		if message.attempted || !t.closed {
			return false
		}
	}
	t.closed = true
	return true
}

func (t *serverTurn) close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
}

func (t *serverTurn) markRunning() {
	select {
	case <-t.running:
	default:
		close(t.running)
	}
}

// markStored notes that the session holds the message, so the next step reads it.
func (t *serverTurn) markStored(messageID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, message := range t.sent {
		if message.messageID == messageID && !message.isStored() {
			close(message.stored)
		}
	}
}

// markRead: a step answers the newest message it was given, and was given every message before that one too.
func (t *serverTurn) markRead(parentID string) {
	t.mu.Lock()
	var read, waiting []*steeredMessage
	for _, message := range t.sent {
		if message.isStored() && message.messageID <= parentID {
			read = append(read, message)
			continue
		}
		waiting = append(waiting, message)
	}
	t.sent = waiting
	t.mu.Unlock()
	t.consume(read)
}

func (t *serverTurn) consume(messages []*steeredMessage) {
	for _, message := range messages {
		t.readIDs = append(t.readIDs, message.messageID)
		t.steering.MarkConsumed(message.id)
	}
}

// markAnswered notes a complete answer. After a failure none counts, since the failure covers what follows.
func (t *serverTurn) markAnswered(parentID string) {
	if t.problem != "" || parentID < t.promptID || parentID <= t.answeredTo {
		return
	}
	t.answeredTo = parentID
	t.answerEnd = t.output.Len()
}

func (t *serverTurn) answeredPlaces() (places []int) {
	for place, id := range append([]string{t.promptID}, t.readIDs...) {
		if id <= t.answeredTo {
			places = append(places, place)
		}
	}
	return places
}

func (t *serverTurn) answeredAll() bool {
	return len(t.answeredPlaces()) == 1+len(t.readIDs)
}

// failUnsettled has the turn's error cover the messages OpenCode may have acted on. Run again, their work could be
// done twice.
func (t *serverTurn) failUnsettled() {
	unsettled := t.attempted()
	for _, message := range unsettled {
		t.forget(message)
	}
	t.consume(unsettled)
}

// settle ends the session's work and takes the unread messages out of it, since they run as turns of their own. The
// error says that a message is left without an answer, or that nobody knows whether it was read.
func (t *serverTurn) settle() error {
	t.steering.Close()
	t.close()
	read := len(t.readIDs)

	ctx, cancel := context.WithTimeout(context.Background(), settleTimeout)
	defer cancel()
	for {
		left, err := t.takeOutUnread(ctx)
		if err != nil {
			log.Warn("⚠️ Could not settle the OpenCode session: %v", err)
		}
		if left == 0 && err == nil {
			if len(t.readIDs) > read && !t.answeredAll() {
				return errCutOff
			}
			return nil
		}
		// The server stores a message after it has accepted it, so one may still turn up.
		select {
		case <-ctx.Done():
			return errCutOff
		case <-t.exited:
			return errServerEnded
		case <-time.After(settlePoll):
		}
	}
}

// takeOutUnread returns how many messages the server may still have. Each try stops the session first: a message
// that turned up late has started it again.
func (t *serverTurn) takeOutUnread(ctx context.Context) (left int, err error) {
	if err := t.api.call(ctx, http.MethodPost, t.path("/abort"), nil, nil); err != nil {
		return len(t.attempted()), err
	}
	if len(t.attempted()) == 0 && !t.eventsCut {
		return 0, nil
	}
	// The events may lag behind, so the session itself says what was read.
	var history []struct {
		Info  messageInfo       `json:"info"`
		Parts []json.RawMessage `json:"parts"`
	}
	if err := t.api.call(ctx, http.MethodGet, t.path("/message"), nil, &history); err != nil {
		return len(t.attempted()), err
	}
	for _, message := range history {
		if message.Info.Role == "assistant" && message.Info.ParentID >= t.promptID {
			for _, part := range message.Parts {
				t.readPart(part)
			}
		}
		t.readMessage(message.Info)
	}
	for _, message := range t.attempted() {
		if !message.isStored() {
			continue
		}
		if err := t.api.call(ctx, http.MethodDelete, t.path("/message/"+message.messageID), nil, nil); err != nil {
			return len(t.attempted()), err
		}
		t.forget(message)
	}
	return len(t.attempted()), nil
}

func (t *serverTurn) attempted() []*steeredMessage {
	t.mu.Lock()
	defer t.mu.Unlock()
	var attempted []*steeredMessage
	for _, message := range t.sent {
		if message.attempted {
			attempted = append(attempted, message)
		}
	}
	return attempted
}

func (t *serverTurn) forget(message *steeredMessage) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sent = slices.DeleteFunc(t.sent, func(sent *steeredMessage) bool { return sent == message })
}

type messageInfo struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionID"`
	Role      string `json:"role"`
	ParentID  string `json:"parentID"`
	Summary   any    `json:"summary"` // true on the message that compacts the session
	Finish    string `json:"finish"`
	Error     any    `json:"error"`
}

// isAnswer is false for a step that OpenCode follows with another one.
func (m messageInfo) isAnswer() bool {
	return m.Error == nil && m.Finish != "" && m.Finish != "tool-calls" && m.Finish != "unknown"
}

func (t *serverTurn) readMessage(info messageInfo) {
	if info.Role == "user" {
		t.hasPrompt = t.hasPrompt || info.ID == t.promptID
		t.markStored(info.ID)
		return
	}
	if info.Role != "assistant" || info.Summary == true {
		return
	}
	t.markRead(info.ParentID)
	if info.isAnswer() {
		t.markAnswered(info.ParentID)
	}
}

type serverEvent struct {
	Type       string          `json:"type"`
	Properties json.RawMessage `json:"properties"`
}

type eventProperties struct {
	ID        string          `json:"id"`
	SessionID string          `json:"sessionID"`
	Info      json.RawMessage `json:"info"`
	Part      json.RawMessage `json:"part"`
	Error     json.RawMessage `json:"error"`
	Status    struct {
		Type string `json:"type"`
	} `json:"status"`
}

func (t *serverTurn) read(event serverEvent) {
	switch event.Type {
	case "session.created", "message.updated", "message.part.updated", "session.error", "session.status", "permission.asked", "question.asked":
	default:
		return
	}
	var properties eventProperties
	if err := json.Unmarshal(event.Properties, &properties); err != nil {
		log.Warn("⚠️ Could not read %s from the OpenCode server: %v", event.Type, err)
		return
	}
	switch event.Type {
	case "session.created":
		var child struct {
			ID       string `json:"id"`
			ParentID string `json:"parentID"`
		}
		if json.Unmarshal(properties.Info, &child) == nil && t.sessions[child.ParentID] {
			t.sessions[child.ID] = true
		}
		return
	case "permission.asked":
		t.refuse(properties, "/permission/"+url.PathEscape(properties.ID)+"/reply", map[string]string{"reply": "reject"})
		return
	case "question.asked":
		t.refuse(properties, "/question/"+url.PathEscape(properties.ID)+"/reject", nil)
		return
	}
	if properties.SessionID != t.sessionID {
		return
	}
	switch event.Type {
	case "message.updated":
		var info messageInfo
		if json.Unmarshal(properties.Info, &info) == nil {
			t.readMessage(info)
		}
	case "message.part.updated":
		t.readPart(properties.Part)
	case "session.error":
		if len(properties.Error) > 0 && string(properties.Error) != "null" {
			t.report(properties.Error)
		}
	case "session.status":
		t.idle = properties.Status.Type == "idle"
		if t.hasPrompt && !t.idle {
			t.markRunning()
		}
	}
}

// refuse answers for the user nobody can ask, as `opencode run` does. Unanswered, the turn would wait forever.
func (t *serverTurn) refuse(asked eventProperties, path string, body any) {
	if !t.sessions[asked.SessionID] {
		return
	}
	log.Info("OpenCode asked for something only a user can answer, which is refused")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), settleTimeout)
		defer cancel()
		if err := t.api.call(ctx, http.MethodPost, path, body, nil); err != nil {
			log.Warn("⚠️ Could not answer the OpenCode server: %v", err)
		}
	}()
}

func (t *serverTurn) readPart(raw json.RawMessage) {
	var part struct {
		ID    string `json:"id"`
		Type  string `json:"type"`
		State struct {
			Status string `json:"status"`
		} `json:"state"`
		Time struct {
			End int64 `json:"end"`
		} `json:"time"`
	}
	if err := json.Unmarshal(raw, &part); err != nil {
		log.Warn("⚠️ Could not read a part from the OpenCode server: %v", err)
		return
	}
	kind := ""
	switch {
	case part.Type == "step-start":
		kind = "step_start"
	case part.Type == "step-finish":
		kind = "step_finish"
	case part.Type == "text" && part.Time.End > 0:
		kind = "text"
	case part.Type == "tool" && (part.State.Status == "completed" || part.State.Status == "error"):
		kind = "tool_use"
	}
	if kind == "" || part.ID != "" && t.told[part.ID] {
		return
	}
	t.told[part.ID] = true
	t.emit(kind, "part", raw)
}

// report retells an error the way OpenCode names it. The messages not sent yet stay out of the failed turn.
func (t *serverTurn) report(raw json.RawMessage) {
	t.close()
	var named struct {
		Name string `json:"name"`
		Data struct {
			Message string `json:"message"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &named)
	message := named.Data.Message
	if message == "" {
		message = named.Name
	}
	if message == "" {
		message = "unknown error"
	}
	if t.problem == "" {
		t.problem = message
	}
	t.emit("error", "error", raw)
}

func (t *serverTurn) fail(err error) {
	var refused *apiError
	if errors.As(err, &refused) && json.Valid(refused.body) {
		t.report(refused.body)
		return
	}
	t.problem = err.Error()
}

func (t *serverTurn) emit(kind, key string, value json.RawMessage) {
	line, err := json.Marshal(map[string]any{"type": kind, "timestamp": time.Now().UnixMilli(), "sessionID": t.sessionID, key: value})
	if err != nil {
		log.Warn("⚠️ Could not encode an OpenCode event: %v", err)
		return
	}
	t.output.Write(line)
	t.output.WriteByte('\n')
	if t.onLine != nil {
		t.onLine(line)
	}
}

type serverAPI struct {
	base     string
	password string
	client   *http.Client
}

// newServerAPI never uses a proxy: the server is on this machine.
func newServerAPI() *serverAPI {
	return &serverAPI{client: &http.Client{Transport: &http.Transport{Proxy: nil}}}
}

type apiError struct {
	status string
	body   []byte
}

func (e *apiError) Error() string {
	return fmt.Sprintf("the OpenCode server answered %s: %s", e.status, clip(string(e.body), 300))
}

func clip(text string, most int) string {
	if len(text) <= most {
		return text
	}
	return strings.ToValidUTF8(text[:most], "") + "..."
}

func (a *serverAPI) send(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var content io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("failed to encode the request: %w", err)
		}
		content = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, a.base+path, content)
	if err != nil {
		return nil, fmt.Errorf("failed to make the request: %w", err)
	}
	request.SetBasicAuth("opencode", a.password)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := a.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("failed to reach the OpenCode server: %w", err)
	}
	if response.StatusCode < 300 {
		return response, nil
	}
	defer func() { _ = response.Body.Close() }()
	said, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	return nil, &apiError{status: response.Status, body: said}
}

func (a *serverAPI) call(ctx context.Context, method, path string, body, result any) error {
	response, err := a.send(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if result == nil {
		_, err = io.Copy(io.Discard, response.Body)
		return err
	}
	return json.NewDecoder(response.Body).Decode(result)
}

// events returns the server's events, starting now. The channel closes when the server or ctx ends.
func (a *serverAPI) events(ctx context.Context) (<-chan serverEvent, error) {
	response, err := a.send(ctx, http.MethodGet, "/event", nil)
	if err != nil {
		return nil, err
	}
	reader := bufio.NewReader(response.Body)
	next := func() (serverEvent, error) {
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				return serverEvent{}, err
			}
			data, isData := bytes.CutPrefix(line, []byte("data:"))
			if !isData {
				continue
			}
			var event serverEvent
			if err := json.Unmarshal(data, &event); err != nil {
				log.Warn("⚠️ Could not read an event of the OpenCode server: %v", err)
				continue
			}
			return event, nil
		}
	}
	// The first event says the server is listening for us, so nothing after this is missed.
	if _, err := next(); err != nil {
		_ = response.Body.Close()
		return nil, fmt.Errorf("the OpenCode server sent no events: %w", err)
	}
	events := make(chan serverEvent, 256)
	go func() {
		defer close(events)
		defer func() { _ = response.Body.Close() }()
		for {
			event, err := next()
			if err != nil {
				return
			}
			select {
			case events <- event:
			case <-ctx.Done():
				return
			}
		}
	}()
	return events, nil
}

const base62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

var messageIDs struct {
	sync.Mutex
	last uint64
}

// newMessageID makes an ID the way OpenCode does. It orders a session's messages by ID, so the time comes first.
func newMessageID(now time.Time) string {
	messageIDs.Lock()
	stamp := max(uint64(now.UnixMilli())*0x1000+1, messageIDs.last+1)
	messageIDs.last = stamp
	messageIDs.Unlock()
	var random strings.Builder
	for range 14 {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(base62))))
		random.WriteByte(base62[n.Int64()])
	}
	return fmt.Sprintf("msg_%012x%s", stamp&(1<<48-1), random.String())
}
