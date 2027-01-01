package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nairid/clients"
	"nairid/models"
)

// slackBackend answers the probe of the Slack tools and hands out reminders.
type slackBackend struct {
	*httptest.Server
	mu        sync.Mutex
	probes    int
	refuse    int // status of a refused probe
	reminders []string
	checks    []models.SlackTurnCheckPayload
}

func newSlackBackend(t *testing.T, reminders ...string) *slackBackend {
	t.Helper()
	b := &slackBackend{reminders: reminders}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		switch r.URL.Path {
		case "/api/agents/mcp/slack":
			b.probes++
			if b.refuse != 0 {
				w.WriteHeader(b.refuse)
			}
			if r.Header.Get("X-Nairi-Job-ID") != "j1" || r.Header.Get("X-Nairi-Turn-ID") == "" {
				w.WriteHeader(http.StatusForbidden)
			}
		case "/api/agents/slack-turn":
			var check models.SlackTurnCheckPayload
			_ = json.NewDecoder(r.Body).Decode(&check)
			b.checks = append(b.checks, check)
			reminder := ""
			if len(b.reminders) > 0 {
				reminder, b.reminders = b.reminders[0], b.reminders[1:]
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"reminder": reminder})
		}
	}))
	t.Cleanup(b.Close)
	return b
}

func bootSlackProcess(t *testing.T, b *slackBackend) *agentProcess {
	t.Helper()
	p := bootAgentProcess(t, filepath.Join(t.TempDir(), "state.json"), b.URL)
	t.Cleanup(p.sender.Close)
	p.handler.SetSlackServer(func(offer models.SlackToolsOffer) *clients.SlackMCP {
		return &clients.SlackMCP{
			Name: offer.ServerName, URL: b.URL + "/api/agents/mcp/slack", Authorization: "Bearer key",
			Headers: map[string]string{},
		}
	})
	return p
}

func slackOffer() *models.SlackToolsOffer {
	return &models.SlackToolsOffer{
		ServerName: "slack", OtherServerName: "nairi-slack", Instructions: "Answer with the tools of {{server}}.",
	}
}

func (p *agentProcess) startWith(t *testing.T, offer *models.SlackToolsOffer) {
	t.Helper()
	first := firstMessagePayload()
	first.SlackTools = offer
	p.handler.runTurn("j1", first.ProcessedMessageID, func(ctx context.Context) error {
		return p.handler.handleStartConversation(ctx, models.BaseMessage{
			ID: "msg_1", Type: models.MessageTypeStartConversation, Payload: first,
		})
	})
	p.waitForOutbox(t)
}

func onlyReply(t *testing.T, calls []models.BaseMessage) models.AssistantMessagePayload {
	t.Helper()
	var found []models.AssistantMessagePayload
	for _, call := range calls {
		if call.Type != models.MessageTypeAssistantMessage {
			continue
		}
		var reply models.AssistantMessagePayload
		if err := unmarshalPayload(call.Payload, &reply); err != nil {
			t.Fatal(err)
		}
		found = append(found, reply)
	}
	if len(found) != 1 {
		t.Fatalf("%d replies, want 1", len(found))
	}
	return found[0]
}

func TestASlackTurnIsRemindedUntilTheBackendIsDone(t *testing.T) {
	b := newSlackBackend(t, "Use {{server}} now.", "Use {{server}} now.")
	p := bootSlackProcess(t, b)
	p.startWith(t, slackOffer())

	starts, continues := p.agent.runs()
	if len(starts) != 1 || len(continues) != 2 {
		t.Fatalf("%d starts and %d continues, want 1 and 2", len(starts), len(continues))
	}
	for _, want := range []string{"Answer with the tools of slack.", "[Message ID: cmsg_1]\n[Sender: ", firstText} {
		if !strings.Contains(starts[0].prompt, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, starts[0].prompt)
		}
	}
	if !strings.Contains(continues[0].prompt, "Use slack now.") || continues[0].sessionID != "session-1" {
		t.Errorf("reminder run = %+v", continues[0])
	}
	if reply := onlyReply(t, p.http.getCalls()); !reply.SlackTools {
		t.Error("the report does not say the turn had the tools")
	}
	if len(b.checks) != 3 || b.checks[0].JobID != "j1" || b.checks[0].ProcessedMessageID != "cmsg_1" {
		t.Errorf("checks = %+v", b.checks)
	}
}

func TestATurnWithoutTheSlackToolsIsAsBefore(t *testing.T) {
	baseline := bootSlackProcess(t, newSlackBackend(t))
	baseline.startWith(t, nil)
	baselineStarts, _ := baseline.agent.runs()

	for name, prepare := range map[string]func(*slackBackend, *agentProcess) *models.SlackToolsOffer{
		"no offer": func(*slackBackend, *agentProcess) *models.SlackToolsOffer { return nil },
		"no gateway": func(_ *slackBackend, p *agentProcess) *models.SlackToolsOffer {
			p.handler.SetSlackServer(func(models.SlackToolsOffer) *clients.SlackMCP { return nil })
			return slackOffer()
		},
		"the tools refuse the turn": func(b *slackBackend, _ *agentProcess) *models.SlackToolsOffer {
			b.refuse = http.StatusForbidden
			return slackOffer()
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newSlackBackend(t, "never sent")
			p := bootSlackProcess(t, b)
			p.startWith(t, prepare(b, p))
			starts, continues := p.agent.runs()
			if len(starts) != 1 || len(continues) != 0 || len(b.checks) != 0 {
				t.Fatalf("%d starts, %d continues, %d checks", len(starts), len(continues), len(b.checks))
			}
			if starts[0] != baselineStarts[0] {
				t.Errorf("the tool got something else than before:\n%+v\n%+v", starts[0], baselineStarts[0])
			}
			reply := onlyReply(t, p.http.getCalls())
			if reply.SlackTools || !strings.Contains(reply.Message, "the answer") {
				t.Errorf("reply = %+v", reply)
			}
			for _, call := range p.http.getCalls() {
				raw, _ := json.Marshal(call)
				if strings.Contains(string(raw), "slack_tools") {
					t.Errorf("a report mentions the tools: %s", raw)
				}
			}
		})
	}
}

func TestAnErrorInASlackTurnStillReachesTheThread(t *testing.T) {
	p := bootSlackProcess(t, newSlackBackend(t))
	p.agent.failNext = errors.New("the login expired")
	p.startWith(t, slackOffer())
	if posts := errorPostsFor(t, p.http.getCalls(), "cmsg_1"); posts != 1 {
		t.Errorf("%d error posts, want 1", posts)
	}
}

func TestTheSlackOfferSurvivesThePollAndARestart(t *testing.T) {
	first := firstMessagePayload()
	offered := offerOf(t, models.UserMessagePayload{
		JobID: first.JobID, Message: first.Message, ProcessedMessageID: first.ProcessedMessageID, SlackTools: slackOffer(),
	})
	polled := newPollBackend(t, offered)
	p := bootAgentProcess(t, filepath.Join(t.TempDir(), "state.json"), polled.URL)
	offers := make(chan models.SlackToolsOffer, 10)
	p.handler.SetSlackServer(func(offer models.SlackToolsOffer) *clients.SlackMCP {
		offers <- offer
		return nil
	})
	p.recoverAndPoll(t, first.ProcessedMessageID)
	if len(offers) != 1 {
		t.Errorf("the start from the poll had %d offers, want 1", len(offers))
	}
	reply := startPayloadForUnstartedJob(models.UserMessagePayload{JobID: "j1", SlackTools: slackOffer()}, &models.JobData{})
	if reply.SlackTools == nil {
		t.Error("a reply that starts the job over lost the offer")
	}
}

func TestFileNotesOfASlackTurnStayOutOfItsText(t *testing.T) {
	with, without := models.AssistantMessagePayload{Message: "a", SlackTools: true}, models.AssistantMessagePayload{Message: "a"}
	with.AddFileNotes(" note")
	without.AddFileNotes(" note")
	if with.Message != "a" || with.FileNotes != " note" || without.Message != "a note" || without.FileNotes != "" {
		t.Errorf("with = %+v, without = %+v", with, without)
	}
}

func TestAMessageThatJoinsASlackTurnBringsItsID(t *testing.T) {
	b := newSlackBackend(t)
	f := newSteerFixture(t)
	f.handler.agentsApiClient = clients.NewAgentsApiClient("k", b.URL, "agent")
	f.handler.SetSlackServer(func(offer models.SlackToolsOffer) *clients.SlackMCP {
		return &clients.SlackMCP{Name: "slack", URL: b.URL + "/api/agents/mcp/slack", Headers: map[string]string{}}
	})
	start := steerableStart("0")
	payload := start.Payload.(models.StartConversationPayload)
	payload.SlackTools = slackOffer()
	start.Payload = payload
	f.dispatcher.Dispatch(start)
	turn := f.nextTurn()
	f.dispatcher.Dispatch(reply("1", "steer"))
	f.delivered(turn, "cmsg_1: [Message ID: cmsg_1]\n\ntext 1")
	turn.steering.MarkConsumed("cmsg_1")
	time.Sleep(30 * time.Millisecond)
	turn.end <- nil
	steered := waitFor(t, f.box, models.MessageTypeMessageSteered)
	want := models.MessageSteeredPayload{JobID: "j1", ProcessedMessageID: "cmsg_1", IntoMessageID: "cmsg_0", SlackTools: true}
	if len(steered) != 1 || steered[0].Payload != want {
		t.Errorf("message_steered = %+v, want %+v", steered, want)
	}
	waitFor(t, f.box, models.MessageTypeAssistantMessage)
	f.idle()
	if len(b.checks) != 1 || len(b.checks[0].SteeredMessageIDs) != 1 {
		t.Fatalf("checks = %+v", b.checks)
	}
	if ages := b.checks[0].SteeredMsAgo; len(ages) != 1 || ages[0] < 30 || ages[0] > 5000 {
		t.Errorf("steered_ms_ago = %v, want about 30", ages)
	}
}
