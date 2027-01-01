package handlers

import (
	"cmp"
	"context"
	"strings"
	"time"

	"nairid/clients"
	"nairid/core/log"
	"nairid/models"
	"nairid/services"
	"nairid/utils"
)

const (
	slackJobHeader  = "X-Nairi-Job-ID"
	slackTurnHeader = "X-Nairi-Turn-ID"

	slackProbeTimeout = 10 * time.Second
	// The backend stops asking earlier. This only ends a turn whose backend never does.
	maxSlackReminders = 5
)

var slackRetryDelays = []time.Duration{time.Second, 3 * time.Second}

// SlackServerFor returns the Slack MCP server for an offer without the headers that name the turn, or nil when this
// agent can't reach it.
type SlackServerFor func(offer models.SlackToolsOffer) *clients.SlackMCP

// SetSlackServer sets where turns with the Slack tools find them. Call it before the first message.
func (mh *MessageHandler) SetSlackServer(serverFor SlackServerFor) {
	mh.slackServer = serverFor
}

// slackTurn is a turn whose agent talks to people with the Slack tools. A nil one is a turn without them: its final
// text is the reply.
type slackTurn struct {
	mh           *MessageHandler
	jobID        string
	messageID    string
	server       *clients.SlackMCP
	instructions string
	// unchecked: the turn ended before the agent could be reminded to answer.
	unchecked bool
}

// openSlackTurn returns nil unless the backend offers the tools and they answer for this turn.
func (mh *MessageHandler) openSlackTurn(
	ctx context.Context, jobID, messageID string, offer *models.SlackToolsOffer,
) *slackTurn {
	if offer == nil || mh.slackServer == nil {
		return nil
	}
	server := mh.slackServer(*offer)
	if server == nil {
		log.Info("💬 Job %s answers with its final text: this agent has no MCP gateway", jobID)
		return nil
	}
	server.Headers[slackJobHeader], server.Headers[slackTurnHeader] = jobID, messageID
	err := retrySlack(ctx, func(ctx context.Context) error { return mh.agentsApiClient.ProbeSlackMCP(ctx, server) })
	if err != nil {
		log.Warn("💬 Job %s answers with its final text: the Slack tools don't answer: %v", jobID, err)
		return nil
	}
	mh.turns.useSlackTools(jobID)
	return &slackTurn{
		mh: mh, jobID: jobID, messageID: messageID, server: server,
		instructions: namingServer(offer.Instructions, server.Name),
	}
}

func namingServer(text, server string) string {
	return strings.ReplaceAll(text, models.SlackToolsServerPlaceholder, server)
}

func retrySlack(ctx context.Context, ask func(ctx context.Context) error) error {
	for attempt := 0; ; attempt++ {
		askCtx, cancel := context.WithTimeout(ctx, slackProbeTimeout)
		err := ask(askCtx)
		cancel()
		if err == nil || attempt == len(slackRetryDelays) || ctx.Err() != nil {
			return err
		}
		if status := clients.AgentMCPStatus(err); status >= 400 && status < 500 {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(slackRetryDelays[attempt]):
		}
	}
}

func (t *slackTurn) context(ctx context.Context) context.Context {
	if t == nil {
		return ctx
	}
	return clients.WithSlackMCP(ctx, t.server)
}

// prompt is what the coding tool gets for the turn's message.
func (t *slackTurn) prompt(message string) string {
	if t == nil {
		return message
	}
	return services.WithInstructions(t.instructions, message)
}

// withMessageID names a message, so the agent can react to it.
func withMessageID(message, messageID string) string {
	label := "[Message ID: " + messageID + "]\n"
	if !strings.HasPrefix(message, "[Sender: ") {
		label += "\n"
	}
	return label + message
}

// slackToolsGone is for the first turn without the tools in a session that had them.
const slackToolsGone = "The Slack tools from earlier in this conversation are off now, and so are their rules. " +
	"Your final message is posted in the thread, so give your answer there."

// withoutTools corrects what a session with the tools was told before, when this turn has none.
func (t *slackTurn) withoutTools(message string, sessionHadThem bool) string {
	if t != nil || !sessionHadThem {
		return message
	}
	return services.WithInstructions(slackToolsGone, message)
}

// endedUnchecked reports whether the backend must see to an answer itself.
func (t *slackTurn) endedUnchecked() bool { return t != nil && t.unchecked }

// remind has the agent go on while it ends its turn without having answered. continueWith runs the same session again.
// The turn's work is done by then, so nothing that goes wrong here fails the turn or loses its session.
func (t *slackTurn) remind(
	ctx context.Context,
	result *services.CLIAgentResult,
	continueWith func(ctx context.Context, sessionID, prompt string) (*services.CLIAgentResult, error),
) *services.CLIAgentResult {
	if t == nil || result == nil {
		return result
	}
	t.unchecked = true
	for range maxSlackReminders {
		if ctx.Err() != nil || IsShuttingDown() || result.SessionID == "" {
			return result
		}
		reminder, err := t.check(ctx)
		if err != nil {
			log.Warn("💬 Could not check whether job %s answered in Slack, ending its turn: %v", t.jobID, err)
			return result
		}
		if reminder == "" {
			break
		}
		if err := t.mh.keepSession(t.jobID, result.SessionID); err != nil {
			log.Warn("⚠️ Failed to save the session of job %s before a reminder: %v", t.jobID, err)
		}
		log.Info("💬 Reminding the agent of job %s to answer in Slack", t.jobID)
		next, err := continueWith(t.context(withoutSteering(ctx)), result.SessionID,
			services.WithInstructions(namingServer(reminder, t.server.Name), ""))
		if err != nil {
			log.Warn("💬 The reminder for job %s failed, ending its turn: %v", t.jobID, err)
			return result
		}
		// The answer is in the first run; a reminded one often ends with just "Done".
		next.Output = cmp.Or(result.Output, next.Output)
		next.SessionID = cmp.Or(next.SessionID, result.SessionID)
		next.Usage = addUsage(result.Usage, next.Usage)
		result = next
	}
	t.unchecked = false
	return result
}

func (t *slackTurn) check(ctx context.Context) (reminder string, err error) {
	newest, err := utils.NewestOutboundAttachment(t.jobID, &t.mh.requestedFiles)
	if err != nil {
		log.Warn("Failed to scan outbound attachments for job %s: %v", t.jobID, err)
	}
	err = retrySlack(ctx, func(ctx context.Context) error {
		payload := models.SlackTurnCheckPayload{JobID: t.jobID, ProcessedMessageID: t.messageID}
		payload.SteeredMessageIDs, payload.SteeredMsAgo = t.mh.turns.steeredMsAgo(t.jobID)
		if !newest.IsZero() {
			ago := time.Since(newest).Milliseconds()
			payload.NewestFileMsAgo = &ago
		}
		reminder, err = t.mh.agentsApiClient.CheckSlackTurn(ctx, payload)
		return err
	})
	return reminder, err
}

// keepSession saves the session of a turn that goes on, so a crash does not start the conversation over.
func (mh *MessageHandler) keepSession(jobID, sessionID string) error {
	job, exists := mh.appState.GetJobData(jobID)
	if !exists || job.ClaudeSessionID == sessionID {
		return nil
	}
	job.ClaudeSessionID = sessionID
	return mh.appState.UpdateJobData(jobID, *job)
}

func addUsage(a, b *services.CLIAgentUsage) *services.CLIAgentUsage {
	if a == nil || b == nil {
		return cmp.Or(a, b)
	}
	return &services.CLIAgentUsage{
		CostUSD:          addKnown(a.CostUSD, b.CostUSD),
		InputTokens:      addKnown(a.InputTokens, b.InputTokens),
		OutputTokens:     addKnown(a.OutputTokens, b.OutputTokens),
		CacheReadTokens:  addKnown(a.CacheReadTokens, b.CacheReadTokens),
		CacheWriteTokens: addKnown(a.CacheWriteTokens, b.CacheWriteTokens),
		Model:            cmp.Or(b.Model, a.Model),
	}
}

func addKnown[T int64 | float64](a, b *T) *T {
	if a == nil || b == nil {
		return cmp.Or(a, b)
	}
	sum := *a + *b
	return &sum
}
