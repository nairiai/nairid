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

// labelled is withMessageID in a turn with the tools, and message in any other.
func (t *slackTurn) labelled(message string) string {
	if t == nil {
		return message
	}
	return withMessageID(message, t.messageID)
}

// remind has the agent go on while it ends its turn without having answered. continueWith runs the same session again.
func (t *slackTurn) remind(
	ctx context.Context,
	result *services.CLIAgentResult,
	continueWith func(ctx context.Context, sessionID, prompt string) (*services.CLIAgentResult, error),
) (*services.CLIAgentResult, error) {
	if t == nil || result == nil {
		return result, nil
	}
	for range maxSlackReminders {
		if ctx.Err() != nil || IsShuttingDown() || result.SessionID == "" {
			return result, nil
		}
		files, err := utils.ScanOutboundAttachments(t.jobID)
		if err != nil {
			log.Warn("Failed to scan outbound attachments for job %s: %v", t.jobID, err)
		}
		var reminder string
		err = retrySlack(ctx, func(ctx context.Context) error {
			var err error
			steered, msAgo := t.mh.turns.steeredMsAgo(t.jobID)
			reminder, err = t.mh.agentsApiClient.CheckSlackTurn(ctx, models.SlackTurnCheckPayload{
				JobID: t.jobID, ProcessedMessageID: t.messageID,
				SteeredMessageIDs: steered, SteeredMsAgo: msAgo, HasFiles: len(files) > 0,
			})
			return err
		})
		if err != nil {
			log.Warn("💬 Could not check whether job %s answered in Slack, ending its turn: %v", t.jobID, err)
			return result, nil
		}
		if reminder == "" {
			return result, nil
		}
		log.Info("💬 Reminding the agent of job %s to answer in Slack", t.jobID)
		next, err := continueWith(t.context(withoutSteering(ctx)), result.SessionID,
			services.WithInstructions(namingServer(reminder, t.server.Name), ""))
		if err != nil {
			return next, err
		}
		next.Usage = addUsage(result.Usage, next.Usage)
		next.Output = cmp.Or(next.Output, result.Output)
		result = next
	}
	return result, nil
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
