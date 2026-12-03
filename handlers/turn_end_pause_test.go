package handlers

import (
	"strings"
	"testing"
	"time"

	"nairid/models"
)

// arrivalOf is when the outbox got the first message of messageType answering processedMessageID whose text
// starts with prefix.
func (o *outbox) arrivalOf(t *testing.T, messageType, processedMessageID, prefix string) time.Time {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	for i, msg := range o.messages {
		var answers, text string
		switch payload := msg.Payload.(type) {
		case models.AssistantMessagePayload:
			answers, text = payload.ProcessedMessageID, payload.Message
		case models.SystemMessagePayload:
			answers, text = payload.ProcessedMessageID, payload.Message
		}
		if msg.Type == messageType && answers == processedMessageID && strings.HasPrefix(text, prefix) {
			return o.arrived[i]
		}
	}
	t.Fatalf("no %s for %s starting with %q", messageType, processedMessageID, prefix)
	return time.Time{}
}

// After a turn queues its reply, nairid waits turnEndPause before it saves the work, so the reply reaches the
// thread before the notice of the save. The tests shorten the pause in TestMain; this test pins its production
// value and that it sits between the reply and the save, at the end of a start and of a follow-up.
func TestTheReplyOfATurnGetsAPauseBeforeTheSaveIsToldInTheThread(t *testing.T) {
	if productionTurnEndPause != 200*time.Millisecond {
		t.Errorf("the pause after a turn's reply is %s, want 200ms", productionTurnEndPause)
	}
	shortened := turnEndPause
	turnEndPause = time.Second
	t.Cleanup(func() { turnEndPause = shortened })

	agent := &turnScriptAgent{}
	r := newSafetyNetRepo(t, "1", agent)
	agent.turns = []func(string){writeIn(t, "first.txt"), writeIn(t, "second.txt")}
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	r.reply("j1", "cmsg_2")

	for _, turn := range []string{"cmsg_1", "cmsg_2"} {
		reply := r.box.arrivalOf(t, models.MessageTypeAssistantMessage, turn, "")
		notice := r.box.arrivalOf(t, models.MessageTypeSystemMessage, turn, "Work saved on branch ")
		if gap := notice.Sub(reply); gap < turnEndPause {
			t.Errorf("turn %s: the save was told %s after the reply, want at least the pause of %s", turn, gap, turnEndPause)
		}
	}
}
