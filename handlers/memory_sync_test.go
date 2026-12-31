package handlers

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"nairid/models"
)

func TestMemorySyncsBeforeAStartAndAfterEveryTurn(t *testing.T) {
	start := func(f *stopFixture, job string) {
		f.handler.HandleMessage(models.BaseMessage{ID: "m1", Type: models.MessageTypeStartConversation,
			Payload: models.StartConversationPayload{JobID: job, Message: "hi", ProcessedMessageID: "pm1"}})
	}
	for name, tt := range map[string]struct {
		run  func(f *stopFixture)
		want []string
	}{
		"start": {func(f *stopFixture) { start(f, "job1") }, []string{"before", "after"}},
		"reply": {func(f *stopFixture) {
			start(f, "job1")
			f.handler.HandleMessage(models.BaseMessage{ID: "m2", Type: models.MessageTypeUserMessage,
				Payload: models.UserMessagePayload{JobID: "job1", Message: "more", ProcessedMessageID: "pm2"}})
		}, []string{"before", "after", "after"}},
		"failed": {func(f *stopFixture) {
			f.agent.failWith = errors.New("boom")
			start(f, "job1")
		}, []string{"before", "after"}},
		"stopped": {func(f *stopFixture) {
			f.agent.blockNext = true
			f.agent.started = make(chan struct{})
			go func() {
				<-f.agent.started
				f.handler.turns.Stop("job1")
			}()
			start(f, "job1")
		}, []string{"before", "after"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newStopFixture(t)
			var got []string
			f.handler.SetMemorySync(func(ctx context.Context, jobIDs []string) {
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 30*time.Second {
					t.Error("the sync has no short time limit")
				}
				if !slices.Equal(jobIDs, []string{"job1"}) {
					t.Errorf("jobs %v", jobIDs)
				}
				if f.handler.RunningTurns() != 1 {
					t.Error("a shutdown would not wait for this sync")
				}
				if f.handler.turns.IsRunning("job1") {
					got = append(got, "before")
				} else {
					got = append(got, "after")
				}
			})
			tt.run(f)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("syncs %v, want %v", got, tt.want)
			}
		})
	}
}
