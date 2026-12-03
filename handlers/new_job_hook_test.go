package handlers

import (
	"context"
	"testing"
)

// The agent's missing repos are cloned at each new job: a start runs the hook once, before the turn. A reply,
// or a start that continues the job's session, runs nothing.
func TestOnlyANewJobRunsTheNewJobHook(t *testing.T) {
	agent := &effortRecordingAgent{model: "gpt-5.5"}
	handler, _ := handlerWithOutbox(t, agent, nil)
	var turnsAtHook []int
	handler.SetOnNewJob(func() { turnsAtHook = append(turnsAtHook, len(agent.turns)) })
	ctx := context.Background()

	for _, step := range []struct {
		name string
		err  func() error
	}{
		{"start j1", func() error { return handler.handleStartConversation(ctx, startOf("j1", "cmsg_1")) }},
		{"reply in j1", func() error { return handler.handleUserMessage(ctx, followUpTo("j1", "cmsg_2")) }},
		{"start j1 again", func() error { return handler.handleStartConversation(ctx, startOf("j1", "cmsg_3")) }},
		{"start j2", func() error { return handler.handleStartConversation(ctx, startOf("j2", "cmsg_4")) }},
	} {
		if err := step.err(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
	}

	if len(turnsAtHook) != 2 || turnsAtHook[0] != 0 || turnsAtHook[1] != 3 {
		t.Errorf("the hook ran before turns %v, want before j1's first turn and before j2's", turnsAtHook)
	}
	if len(agent.turns) != 4 {
		t.Errorf("the agent took the turns %v, want four", agent.turns)
	}
}
