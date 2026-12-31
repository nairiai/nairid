package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nairid/core"
	"nairid/models"
	"nairid/services"
)

// savedKey reads one key of job j1 from the state file, and whether the file has the job.
func savedKey(t *testing.T, statePath, key string) (value string, hasJob bool) {
	t.Helper()
	data, err := os.ReadFile(statePath)
	if err != nil {
		t.Errorf("read the state file: %v", err)
		return "", false
	}
	var file struct {
		Jobs map[string]map[string]json.RawMessage `json:"jobs"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Errorf("parse the state file: %v", err)
		return "", false
	}
	job, hasJob := file.Jobs["j1"]
	return string(job[key]), hasJob
}

// The key is written only for a look-only Claude Code job, so every other job's saved row is the same as
// before the key existed.
// Every job has rules now, so every Claude Code session nairid starts, except on Windows, saves the flag.
func TestEveryClaudeCodeJobNotOnWindowsSavesSessionHasRules(t *testing.T) {
	for _, platform := range platforms {
		for _, mode := range append([]models.AgentMode{models.AgentModeAsk}, mayChangeCodeModes...) {
			for _, setup := range []folderTestSetup{everyJobMode[0], everyJobMode[2]} {
				for _, tool := range everyTool {
					t.Run(platform+", "+string(mode)+", "+setup.name+", "+tool, func(t *testing.T) {
						runAsNairidOn(t, platform)
						handler, _ := handlerInFolderSetup(t, setup, &promptRecordingAgent{name: tool})
						want := ""
						if platform == "linux" && tool == "claude" {
							want = "true"
						}
						var writes atomic.Int32
						restore := models.SetAfterPersistForTest(func(statePath string) {
							if got, hasJob := savedKey(t, statePath, "session_has_rules"); hasJob {
								writes.Add(1)
								if got != want {
									t.Errorf("a write saved session_has_rules %q, want %q", got, want)
								}
							}
						})
						defer restore()

						runTwoTurns(t, handler, mode, "")

						if writes.Load() < 4 {
							t.Errorf("checked %d writes of the job, want the writes of both turns", writes.Load())
						}
					})
				}
			}
		}
	}
}

// claudeCodeAgent is an effortRecordingAgent that nairid takes for Claude Code.
type claudeCodeAgent struct{ *effortRecordingAgent }

func (claudeCodeAgent) AgentName() string { return "claude" }

func lookOnlyStartOf(jobID, processedMessageID string) models.BaseMessage {
	msg := startOf(jobID, processedMessageID)
	payload := msg.Payload.(models.StartConversationPayload)
	payload.Mode = models.AgentModeAsk
	msg.Payload = payload
	return msg
}

func TestEveryWriteOfALookOnlyClaudeCodeStartSavesSessionHasRules(t *testing.T) {
	runAsNairidOn(t, "linux")
	for _, tc := range []struct {
		turn      string
		agent     *effortRecordingAgent
		stopped   bool
		noSession bool
	}{
		{turn: "finishes", agent: &effortRecordingAgent{}},
		{turn: "times out", agent: &effortRecordingAgent{nextTurnErr: &core.ErrSessionTimeout{Timeout: time.Hour, SessionID: "session-1", Err: errors.New("signal: killed")}}},
		{turn: "is stopped", agent: &effortRecordingAgent{}, stopped: true},
		{turn: "fails before a session", agent: &effortRecordingAgent{failsNextStart: true}, noSession: true},
	} {
		t.Run("the turn "+tc.turn, func(t *testing.T) {
			handler, _ := handlerInFolderSetup(t, everyJobMode[0], claudeCodeAgent{tc.agent})
			var writes atomic.Int32
			restore := models.SetAfterPersistForTest(func(statePath string) {
				if got, hasJob := savedKey(t, statePath, "session_has_rules"); hasJob {
					writes.Add(1)
					if got != "true" {
						t.Errorf("a write saved session_has_rules %q, want true", got)
					}
				}
			})
			defer restore()
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			if tc.stopped {
				stop()
			}

			_ = handler.handleStartConversation(ctx, lookOnlyStartOf("j1", "cmsg_1"))

			job, _ := handler.appState.GetJobData("j1")
			if (job.ClaudeSessionID == "") != tc.noSession {
				t.Fatalf("the turn left session %q", job.ClaudeSessionID)
			}
			if writes.Load() < 2 || !job.SessionHasRules {
				t.Errorf("after %d writes the job has session_has_rules %v, want true", writes.Load(), job.SessionHasRules)
			}
		})
	}
}

// A job that lost its session starts over: the new session has the rule in its system prompt when it began
// with it there, and the job saves how the new session began, not how the earlier one did.
func TestASessionStartedOverSavesHowItBegan(t *testing.T) {
	t.Run("a job of the older version, on Linux", func(t *testing.T) {
		runAsNairidOn(t, "linux")
		agent := &promptRecordingAgent{name: "claude"}
		handler, _ := handlerInFolderSetup(t, everyJobMode[0], agent)
		if err := handler.appState.UpdateJobData("j1", models.JobData{
			JobID: "j1", PullRequestID: "none", Status: models.JobStatusCompleted, Mode: models.AgentModeAsk,
		}); err != nil {
			t.Fatal(err)
		}

		if err := handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_1")); err != nil {
			t.Fatalf("reply that starts over: %v", err)
		}
		if job, _ := handler.appState.GetJobData("j1"); !job.SessionHasRules {
			t.Error("the job did not save that its new session has the rule")
		}
		if err := handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_2")); err != nil {
			t.Fatalf("follow-up: %v", err)
		}

		prompts, systemPrompts := agent.turns()
		if len(prompts) != 2 {
			t.Fatalf("ran %d turns, want 2", len(prompts))
		}
		for i := range prompts {
			assertTheRuleOnce(t, "claude", agentRun{prompt: prompts[i], systemPrompt: systemPrompts[i]})
		}
	})

	t.Run("a job whose session had the rule, started over on Windows", func(t *testing.T) {
		runAsNairidOn(t, "windows")
		agent := &promptRecordingAgent{name: "claude"}
		handler, _ := handlerInFolderSetup(t, everyJobMode[0], agent)
		if err := handler.appState.UpdateJobData("j1", models.JobData{
			JobID: "j1", PullRequestID: "none", Status: models.JobStatusCompleted, Mode: models.AgentModeAsk,
			SessionHasRules: true,
		}); err != nil {
			t.Fatal(err)
		}

		if err := handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_1")); err != nil {
			t.Fatalf("reply that starts over: %v", err)
		}
		if err := handler.handleUserMessage(context.Background(), followUpTo("j1", "cmsg_2")); err != nil {
			t.Fatalf("follow-up: %v", err)
		}

		if job, _ := handler.appState.GetJobData("j1"); job.SessionHasRules {
			t.Error("the job kept session_has_rules of its lost session")
		}
		prompts, systemPrompts := agent.turns()
		if len(prompts) != 2 {
			t.Fatalf("ran %d turns, want 2", len(prompts))
		}
		for i := range prompts {
			if !strings.HasPrefix(prompts[i], services.WithInstructions(agreedLookOnlyRule, "")) || strings.Contains(systemPrompts[i], agreedLookOnlyRule) {
				t.Errorf("turn %d did not get the rule in front of the message only:\nmessage:\n%s\nsystem prompt:\n%s", i+1, prompts[i], systemPrompts[i])
			}
		}
	})
}
