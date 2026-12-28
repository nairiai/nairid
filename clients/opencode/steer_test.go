package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"nairid/clients"
	"nairid/core"
)

// installFakeOpenCode puts an opencode on PATH whose server is TestFakeOpenCodeServer, playing scene. What it was
// asked goes to the returned file.
func installFakeOpenCode(t *testing.T, version, scene string) (record string) {
	t.Helper()
	dir := t.TempDir()
	record = filepath.Join(dir, "record")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	steeringOnce, standaloneOnce = sync.Once{}, sync.Once{}
	starts, unread, idle, poll := serverStartTimeout, unreadGrace, idleGrace, settlePoll
	unreadGrace, idleGrace, settlePoll = 300*time.Millisecond, 300*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() {
		steeringOnce, standaloneOnce = sync.Once{}, sync.Once{}
		serverStartTimeout, unreadGrace, idleGrace, settlePoll = starts, unread, idle, poll
	})
	script := `#!/bin/sh
if [ "$1" = --version ]; then echo '` + version + `'; exit; fi
printf 'arg %s\n' "$@" >> '` + record + `'
if [ "$1" != serve ]; then echo '{"type":"text","sessionID":"ses_run","part":{"text":"from run"}}'; exit; fi
FAKE_OPENCODE_SCENE='` + scene + `' FAKE_OPENCODE_RECORD='` + record + `' exec '` + os.Args[0] + `' -test.run '^TestFakeOpenCodeServer$'
`
	if err := os.WriteFile(filepath.Join(dir, "opencode"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	return record
}

// TestFakeOpenCodeServer is not a test: it is the server that installFakeOpenCode runs.
func TestFakeOpenCodeServer(t *testing.T) {
	scene := os.Getenv("FAKE_OPENCODE_SCENE")
	if scene == "" {
		t.Skip("only runs as the fake server")
	}
	if scene == "no server" {
		fmt.Println("cannot listen")
		os.Exit(3)
	}
	fake := &fakeServer{scene: scene, events: make(chan string, 100), steered: make(chan string, 10)}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("opencode server listening on http://%s\n", listener.Addr())
	_ = http.Serve(listener, fake)
}

type fakeServer struct {
	scene   string
	events  chan string
	steered chan string

	mu       sync.Mutex
	messages []string
}

func (f *fakeServer) event(kind, properties string) {
	f.events <- fmt.Sprintf(`{"type":"%s","properties":%s}`, kind, properties)
}

func (f *fakeServer) message(info string) {
	f.mu.Lock()
	f.messages = append(f.messages, `{"info":`+info+`}`)
	f.mu.Unlock()
}

func (f *fakeServer) user(id string) {
	info := fmt.Sprintf(`{"id":"%s","sessionID":"ses_1","role":"user"}`, id)
	f.message(info)
	f.event("message.updated", `{"sessionID":"ses_1","info":`+info+`}`)
}

func (f *fakeServer) assistant(parent string) {
	info := fmt.Sprintf(`{"id":"msg_a","sessionID":"ses_1","role":"assistant","parentID":"%s"}`, parent)
	f.message(info)
	f.event("message.updated", `{"sessionID":"ses_1","info":`+info+`}`)
}

func (f *fakeServer) part(part string) {
	f.event("message.part.updated", `{"sessionID":"ses_1","part":`+part+`}`)
}

func (f *fakeServer) status(status string) {
	f.event("session.status", `{"sessionID":"ses_1","status":{"type":"`+status+`"}}`)
}

func (f *fakeServer) finish(text string) {
	f.part(`{"type":"text","text":"half"}`)
	f.part(`{"type":"text","text":"` + text + `","time":{"start":1,"end":2}}`)
	f.part(`{"type":"step-finish","reason":"stop"}`)
	f.status("idle")
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, password, _ := r.BasicAuth()
	if name != "opencode" || password == "" || password != os.Getenv("OPENCODE_SERVER_PASSWORD") {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	asked, _ := json.Marshal(body)
	record, err := os.OpenFile(os.Getenv("FAKE_OPENCODE_RECORD"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err == nil {
		_, _ = fmt.Fprintf(record, "%s %s %s\n", r.Method, r.URL.Path, asked)
		_ = record.Close()
	}
	switch path := r.Method + " " + r.URL.Path; path {
	case "GET /event":
		_, _ = fmt.Fprint(w, "data: {\"type\":\"server.connected\",\"properties\":{}}\n\n")
		for {
			w.(http.Flusher).Flush()
			select {
			case event := <-f.events:
				_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
			case <-r.Context().Done():
				return
			}
		}
	case "POST /session", "GET /session/ses_1":
		if f.scene == "stuck" {
			<-r.Context().Done()
			return
		}
		_, _ = fmt.Fprint(w, `{"id":"ses_1"}`)
	case "GET /session/status":
		_, _ = fmt.Fprint(w, `{}`)
	case "POST /session/ses_1/message":
		f.play(w, r)
	case "POST /session/ses_1/prompt_async":
		w.WriteHeader(http.StatusNoContent)
		id, _ := body["messageID"].(string)
		f.user(id)
		f.steered <- id
	case "GET /session/ses_1/message":
		f.mu.Lock()
		_, _ = fmt.Fprintf(w, "[%s]", strings.Join(f.messages, ","))
		f.mu.Unlock()
	case "POST /session/ses_1/abort", "POST /permission/per_1/reply", "POST /question/que_1/reject":
		_, _ = fmt.Fprint(w, `true`)
	default:
		if r.Method == http.MethodDelete {
			_, _ = fmt.Fprint(w, `true`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeServer) play(w http.ResponseWriter, r *http.Request) {
	f.user("msg_000000000000first")
	f.status("busy")
	f.assistant("msg_000000000000first")
	f.part(`{"type":"step-start"}`)
	switch f.scene {
	case "plain":
		f.event("session.created", `{"info":{"id":"ses_child","parentID":"ses_1"}}`)
		f.event("message.part.updated", `{"sessionID":"ses_child","part":{"type":"text","text":"from a subagent","time":{"end":2}}}`)
		f.event("permission.asked", `{"id":"per_1","sessionID":"ses_child"}`)
		f.event("question.asked", `{"id":"que_1","sessionID":"ses_1"}`)
		f.part(`{"type":"tool","tool":"bash","state":{"status":"running"}}`)
		f.part(`{"type":"tool","tool":"bash","state":{"status":"completed"}}`)
		time.Sleep(100 * time.Millisecond)
		f.finish("done")
	case "no idle event":
		f.part(`{"type":"text","text":"done","time":{"end":2}}`)
	case "reads two":
		<-f.steered
		f.assistant(<-f.steered)
		f.finish("done")
	case "reads after its answer":
		steered := <-f.steered
		f.status("idle")
		go func() {
			time.Sleep(100 * time.Millisecond)
			f.status("busy")
			f.assistant(steered)
			f.finish("done")
		}()
	case "never reads":
		<-f.steered
		f.finish("done")
	case "read, but the event is lost":
		f.message(`{"id":"msg_b","role":"assistant","parentID":"` + <-f.steered + `"}`)
		f.finish("done")
	case "works on":
		<-r.Context().Done()
	case "dies":
		os.Exit(4)
	case "refuses":
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"name":"UnknownError","data":{"message":"no such model"}}`)
		return
	case "fails":
		f.event("session.error", `{"sessionID":"ses_1","error":{"name":"APIError","data":{"message":"out of credit"}}}`)
		f.status("idle")
	}
	_, _ = fmt.Fprint(w, `{}`)
}

func steered(t *testing.T) (context.Context, *clients.Steering) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	steering := clients.NewSteering(ctx, nil)
	return clients.WithSteering(ctx, steering), steering
}

func recorded(t *testing.T, file string) string {
	t.Helper()
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func deliverOnceOpen(t *testing.T, steering *clients.Steering, ids ...string) {
	t.Helper()
	go func() {
		<-steering.Opened()
		for _, id := range ids {
			if err := steering.Deliver(id, "text of "+id); err != nil {
				t.Errorf("deliver %s: %v", id, err)
			}
		}
	}()
}

func TestOpenCodeReadsMessagesWhileItWorks(t *testing.T) {
	record := installFakeOpenCode(t, "1.19.6", "reads two")
	ctx, steering := steered(t)
	deliverOnceOpen(t, steering, "cmsg_2", "cmsg_3")
	var told []string
	dir := t.TempDir()
	out, err := NewOpenCodeClient().StartNewSession(ctx, "the first prompt",
		&clients.OpenCodeOptions{Model: "some/deep/model", Effort: "high", WorkDir: dir}, func(line []byte) { told = append(told, string(line)) })
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Join(told, "\n"); out != want {
		t.Errorf("output %q differs from the lines told %q", out, want)
	}
	if !slices.Equal(steering.ConsumedIDs(), []string{"cmsg_2", "cmsg_3"}) {
		t.Errorf("read messages = %q", steering.ConsumedIDs())
	}
	if err := steering.Deliver("cmsg_4", "late"); !errors.Is(err, clients.ErrSteeringClosed) {
		t.Errorf("a message after the turn got %v", err)
	}
	sent := recorded(t, record)
	for _, want := range []string{
		"arg 127.0.0.1", "arg --mdns=false", `"model":{"modelID":"deep/model","providerID":"some"}`, `"variant":"high"`, `"agent":"build"`,
		`"text":"the first prompt"`, `"text":"text of cmsg_2"`, `{"action":"deny","pattern":"*","permission":"question"}`,
	} {
		if !strings.Contains(sent, want) {
			t.Errorf("OpenCode was not given %s: %s", want, sent)
		}
	}
	if strings.Contains(sent, "DELETE") {
		t.Errorf("a message that was read is taken out: %s", sent)
	}
}

func TestOpenCodeServerTurnReadsLikeOpenCodeRun(t *testing.T) {
	record := installFakeOpenCode(t, "1.19.6", "plain")
	ctx, _ := steered(t)
	out, err := NewOpenCodeClient().ContinueSession(ctx, "ses_1", "again", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for line := range strings.Lines(out) {
		var said struct{ Type, SessionID string }
		if err := json.Unmarshal([]byte(line), &said); err != nil || said.SessionID != "ses_1" {
			t.Errorf("line %q: session %q, %v", line, said.SessionID, err)
		}
		kinds = append(kinds, said.Type)
	}
	if want := []string{"step_start", "tool_use", "text", "step_finish"}; !slices.Equal(kinds, want) {
		t.Errorf("lines = %q, want %q", kinds, want)
	}
	if strings.Contains(out, "half") || strings.Contains(out, "subagent") {
		t.Errorf("output has text that is not an answer: %s", out)
	}
	sent := recorded(t, record)
	for _, want := range []string{"GET /session/ses_1 ", `POST /permission/per_1/reply {"reply":"reject"}`, "POST /question/que_1/reject"} {
		if !strings.Contains(sent, want) {
			t.Errorf("OpenCode was not asked %s: %s", want, sent)
		}
	}
	if strings.Contains(sent, "POST /session {") {
		t.Error("a resumed conversation got a new session")
	}
}

func TestATurnEndsWithoutAnIdleEvent(t *testing.T) {
	installFakeOpenCode(t, "1.19.6", "no idle event")
	ctx, _ := steered(t)
	if out, err := NewOpenCodeClient().StartNewSession(ctx, "hi", nil, nil); err != nil || !strings.Contains(out, "done") {
		t.Errorf("out = %q, err = %v", out, err)
	}
}

func TestAMessageAtTheEndOfATurnIsHandledOnce(t *testing.T) {
	for scene, want := range map[string]struct {
		read    []string
		deleted bool
	}{
		"reads after its answer":      {read: []string{"cmsg_2"}},
		"read, but the event is lost": {read: []string{"cmsg_2"}},
		"never reads":                 {deleted: true},
	} {
		t.Run(scene, func(t *testing.T) {
			record := installFakeOpenCode(t, "1.19.6", scene)
			ctx, steering := steered(t)
			deliverOnceOpen(t, steering, "cmsg_2")
			out, err := NewOpenCodeClient().StartNewSession(ctx, "hi", nil, nil)
			if err != nil || !strings.Contains(out, `"text":"done"`) {
				t.Errorf("out = %q, err = %v", out, err)
			}
			if !slices.Equal(steering.ConsumedIDs(), want.read) {
				t.Errorf("read messages = %q, want %q", steering.ConsumedIDs(), want.read)
			}
			if deleted := strings.Contains(recorded(t, record), "DELETE /session/ses_1/message/msg_"); deleted != want.deleted {
				t.Errorf("message taken out = %v, want %v", deleted, want.deleted)
			}
		})
	}
}

func TestAStoppedOpenCodeTurnGivesUnreadMessagesBack(t *testing.T) {
	record := installFakeOpenCode(t, "1.19.6", "works on")
	ctx, steering := steered(t)
	ctx, stop := context.WithCancel(ctx)
	deliverOnceOpen(t, steering, "cmsg_2")
	go func() {
		defer stop()
		for ctx.Err() == nil {
			sent, _ := os.ReadFile(record)
			if strings.Contains(string(sent), "prompt_async") {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	_, err := NewOpenCodeClient().StartNewSession(ctx, "hi", nil, nil)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	var commandErr *core.ErrClaudeCommandErr
	if !errors.As(err, &commandErr) || !strings.Contains(commandErr.Output, `"sessionID":"ses_1"`) {
		t.Errorf("the error does not name the session: %v", err)
	}
	if len(steering.ConsumedIDs()) > 0 {
		t.Errorf("read messages = %q", steering.ConsumedIDs())
	}
	sent := recorded(t, record)
	for _, want := range []string{"POST /session/ses_1/abort", "DELETE /session/ses_1/message/msg_"} {
		if !strings.Contains(sent, want) {
			t.Errorf("OpenCode was not asked %s: %s", want, sent)
		}
	}
}

func TestAFailedOpenCodeTurnIsNotRunAgain(t *testing.T) {
	for scene, want := range map[string]string{
		"refuses": "no such model",
		"fails":   "out of credit",
		"dies":    "exit status 4",
	} {
		t.Run(scene, func(t *testing.T) {
			record := installFakeOpenCode(t, "1.19.6", scene)
			ctx, _ := steered(t)
			_, err := NewOpenCodeClient().StartNewSession(ctx, "hi", nil, nil)
			var commandErr *core.ErrClaudeCommandErr
			if !errors.As(err, &commandErr) || !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want %q", err, want)
			}
			var killed *core.ErrAgentKilled
			if errors.As(err, &killed) {
				t.Errorf("err = %v says OpenCode was killed", err)
			}
			if strings.Contains(recorded(t, record), "arg run") {
				t.Error("the prompt ran twice")
			}
		})
	}
}

func TestOpenCodeRunTakesTurnsThatCannotBeSteered(t *testing.T) {
	for name, test := range map[string]struct {
		version, scene string
		steered        bool
	}{
		"no steering":          {"1.19.6", "plain", false},
		"older version":        {"1.19.5", "plain", true},
		"version 2":            {"2.0.0", "plain", true},
		"server doesn't start": {"1.19.6", "no server", true},
		"server gets stuck":    {"1.19.6", "stuck", true},
	} {
		t.Run(name, func(t *testing.T) {
			record := installFakeOpenCode(t, test.version, test.scene)
			if test.scene == "stuck" {
				serverStartTimeout = time.Second
			}
			ctx := context.Background()
			if test.steered {
				ctx, _ = steered(t)
			}
			out, err := NewOpenCodeClient().StartNewSession(ctx, "hi", nil, nil)
			if err != nil || !strings.Contains(out, "from run") {
				t.Errorf("out = %q, err = %v", out, err)
			}
			if tried := strings.Contains(recorded(t, record), "arg serve"); tried != (test.scene != "plain") {
				t.Errorf("server started = %v", tried)
			}
		})
	}
}

func TestMessageIDsAscendLikeOpenCodes(t *testing.T) {
	now := time.UnixMilli(1798481576593)
	first, second := newMessageID(now), newMessageID(now)
	if first >= second {
		t.Errorf("%s does not come before %s", first, second)
	}
	if !regexp.MustCompile(`^msg_[0-9a-f]{12}[0-9A-Za-z]{14}$`).MatchString(first) {
		t.Errorf("ID = %s", first)
	}
}
