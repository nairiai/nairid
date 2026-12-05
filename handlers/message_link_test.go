package handlers

import (
	"context"
	"testing"

	"nairid/models"
)

func TestRepliesKeepTheOriginalPRThread(t *testing.T) {
	const root = "https://example.slack.com/archives/C123/p100"
	handler, _ := handlerWithOutbox(t, &effortRecordingAgent{}, nil)
	err := handler.handleStartConversation(context.Background(), models.BaseMessage{
		Payload: models.StartConversationPayload{JobID: "job", ProcessedMessageID: "start", Message: "start", MessageLink: root},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, reply := range []models.UserMessagePayload{
		{JobID: "job", ProcessedMessageID: "reply-1", Message: "continue", MessageLink: "https://example.slack.com/archives/C123/p200"},
		{JobID: "job", ProcessedMessageID: "reply-2", Message: "continue"},
	} {
		if err := handler.handleUserMessage(context.Background(), models.BaseMessage{Payload: reply}); err != nil {
			t.Fatal(err)
		}
		job, ok := handler.appState.GetJobData("job")
		if !ok || job.MessageLink != root {
			t.Fatalf("reply %s lost the original PR thread: %+v", reply.ProcessedMessageID, job)
		}
	}
}
