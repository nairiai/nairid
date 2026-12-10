package handlers

import (
	"slices"
	"testing"

	"nairid/models"
	"nairid/usecases"
)

// threadTexts are the texts the outbox got for one message of the thread.
func threadTexts(box *outbox, processedMessageID string) []string {
	var texts []string
	for _, msg := range box.ofType(models.MessageTypeSystemMessage) {
		if payload, ok := msg.Payload.(models.SystemMessagePayload); ok && payload.ProcessedMessageID == processedMessageID {
			texts = append(texts, payload.Message)
		}
	}
	return texts
}

func TestTheCommitLineLinksTheRepoWithoutItsLogin(t *testing.T) {
	handler, box := handlerWithOutbox(t, &promptRecordingAgent{}, nil)
	for i, c := range []struct{ repositoryURL, pullRequest, want string }{
		{"https://github.com/acme/api", "https://github.com/acme/api/pull/12",
			"New commit added: [abc1234](https://github.com/acme/api/commit/abc1234def) in [#12](https://github.com/acme/api/pull/12)"},
		{"https://x-access-token:FAKE@github.com/acme/api", "https://github.com/acme/api/pull/12",
			"New commit added: [abc1234](https://github.com/acme/api/commit/abc1234def) in [#12](https://github.com/acme/api/pull/12)"},
		{"https://github.acme.com/acme/api", "",
			"New commit added: [abc1234](https://github.acme.com/acme/api/commit/abc1234def)"},
		{"https://oauth2:FAKE@gitlab.com/group/sub/project", "",
			"New commit added: [abc1234](https://gitlab.com/group/sub/project/commit/abc1234def)"},
		{"https://someone:FA@KE@gitlab.example.com/group/project", "",
			"New commit added: [abc1234](https://gitlab.example.com/group/project/commit/abc1234def)"},
		{"https://FAKE@github.com/acme/api", "https://github.com/acme/api/pull/12",
			"New commit added: [abc1234](https://github.com/acme/api/commit/abc1234def) in [#12](https://github.com/acme/api/pull/12)"},
	} {
		processedMessageID := "cmsg_" + string(rune('a'+i))
		result := &usecases.AutoCommitResult{CommitHash: "abc1234def", RepositoryURL: c.repositoryURL, PullRequestLink: c.pullRequest}
		if err := handler.sendGitActivitySystemMessage(result, processedMessageID, "j1"); err != nil {
			t.Fatal(err)
		}
		box.flush()
		if got := threadTexts(box, processedMessageID); !slices.Equal(got, []string{c.want}) {
			t.Errorf("%s: the thread got %q, want %q", c.repositoryURL, got, c.want)
		}
	}
}

func TestEveryThreadTextNairidSendsIsCleanedOfLoginsInLinks(t *testing.T) {
	handler, box := handlerWithOutbox(t, &promptRecordingAgent{}, nil)
	const text = "Files of [the job](https://oauth2:FAKE@gitlab.com/group/project/-/tree/nairid/x) were saved."
	const want = "Files of [the job](https://gitlab.com/group/project/-/tree/nairid/x) were saved."
	if err := handler.sendSystemMessage(text, "cmsg_sent", "j1"); err != nil {
		t.Fatal(err)
	}
	handler.postLater(text, "cmsg_later", "j1")
	waitUntil(t, func() bool { box.flush(); return len(threadTexts(box, "cmsg_later")) == 1 })
	for _, processedMessageID := range []string{"cmsg_sent", "cmsg_later"} {
		if got := threadTexts(box, processedMessageID); !slices.Equal(got, []string{want}) {
			t.Errorf("%s: the thread got %q, want %q", processedMessageID, got, want)
		}
	}
}
