package handlers

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"nairid/clients"
	"nairid/core"
	"nairid/core/log"
	"nairid/models"
	"nairid/services"
	"nairid/usecases"
)

func (mh *MessageHandler) handleStopTurn(msg models.BaseMessage) error {
	var payload models.StopTurnPayload
	if err := unmarshalPayload(msg.Payload, &payload); err != nil {
		return fmt.Errorf("failed to unmarshal stop turn payload: %w", err)
	}
	if payload.JobID == "" {
		return fmt.Errorf("stop turn message has no job id")
	}
	if payload.Released {
		mh.turns.markReleased(payload.JobID)
	}
	// A released job is another agent's now: nothing of it stays here. Its running turn is marked
	// before it is cancelled, so it saves and pushes nothing and forgets the job when it ends.
	forgetNow := payload.Released && !mh.turns.releaseAfterTurn(payload.JobID)
	mh.stopTurn(payload.JobID, payload.RequestedBy, payload.RequestedAt)
	if forgetNow {
		mh.forgetJob(payload.JobID)
	}
	return nil
}

func (mh *MessageHandler) forgetJob(jobID string) {
	if jobData, exists := mh.appState.GetJobData(jobID); exists && usesJobFolder(jobData) {
		log.Info("📁 The folder of job %s stays until all its work is on GitHub", jobID)
	} else if exists && jobData.WorktreePath != "" {
		if err := mh.gitUseCase.CleanupJobWorktree(jobData.WorktreePath, jobData.BranchName); err != nil {
			log.Warn("⚠️ Failed to clean up the worktree of job %s: %v", jobID, err)
		}
	}
	if err := mh.appState.RemoveQueuedMessagesForJob(jobID); err != nil {
		log.Warn("⚠️ Failed to clean up queued messages for job %s: %v", jobID, err)
	}
	if err := mh.appState.RemoveJob(jobID); err != nil {
		log.Error("❌ Failed to forget job %s: %v", jobID, err)
		return
	}
	if mh.jobEvictor != nil {
		mh.jobEvictor.EvictJob(jobID)
	}
	log.Info("🔁 Forgot job %s; it is another agent's now", jobID)
}

// A running turn is answered by runTurn once its handler returns; anything else at once.
func (mh *MessageHandler) stopTurn(jobID, requestedBy, requestedAt string) (droppedIDs []string) {
	if !mh.turns.claimStopRequest(jobID, requestedAt) {
		log.Info("🛑 Stop request for job %s already handled (requested at %s)", jobID, requestedAt)
		return nil
	}
	running := mh.turns.Stop(jobID)
	dropped := mh.dropQueuedMessages(jobID)
	if running {
		log.Info("🛑 Stopping the running turn of job %s (requested by %q)", jobID, requestedBy)
		return dropped
	}
	if len(dropped) == 0 {
		log.Info("🛑 Stop requested for job %s but no turn is running", jobID)
		mh.sendTurnStopped(jobID, "", models.TurnStopOutcomeNotRunning)
		return nil
	}
	log.Info("🛑 Stop requested for job %s before its turn started; %d waiting message(s) dropped", jobID, len(dropped))
	mh.jobEvictor.EvictJob(jobID)
	mh.sendTurnStopped(jobID, dropped[0], models.TurnStopOutcomeStopped)
	return dropped
}

// The backend ended the messages that were waiting when the stop was pressed.
func (mh *MessageHandler) dropQueuedMessages(jobID string) (droppedIDs []string) {
	if mh.jobEvictor == nil {
		return nil
	}
	for _, queued := range mh.jobEvictor.DropQueuedMessages(jobID) {
		switch queued.Type {
		case models.MessageTypeStartConversation:
			var start models.StartConversationPayload
			if err := unmarshalPayload(queued.Payload, &start); err != nil {
				log.Warn("⚠️ Failed to read dropped message of job %s: %v", jobID, err)
				continue
			}
			droppedIDs = append(droppedIDs, start.ProcessedMessageID)
			kept := jobDataForStart(start)
			if earlier, exists := mh.appState.GetJobData(jobID); exists {
				kept.StartedAt, kept.PullRequests, kept.WorkSavedTold = earlier.StartedAt, earlier.PullRequests, earlier.WorkSavedTold
				kept.MessageLink = cmp.Or(earlier.MessageLink, kept.MessageLink)
				if usesJobFolder(earlier) {
					kept.BranchName, kept.WorktreePath, kept.Repos = earlier.BranchName, earlier.WorktreePath, earlier.Repos
				}
			}
			if err := mh.keepJobWithoutSession(kept); err != nil {
				log.Error("❌ %v", err)
			}
		case models.MessageTypeUserMessage:
			var reply models.UserMessagePayload
			if err := unmarshalPayload(queued.Payload, &reply); err != nil {
				log.Warn("⚠️ Failed to read dropped message of job %s: %v", jobID, err)
				continue
			}
			droppedIDs = append(droppedIDs, reply.ProcessedMessageID)
		}
	}
	// Their handlers would have taken them off the crash-recovery queue; nothing else will.
	if err := mh.appState.RemoveQueuedMessagesForJob(jobID); err != nil {
		log.Warn("⚠️ Failed to clean up queued messages for job %s: %v", jobID, err)
	}
	return droppedIDs
}

// The turn's CLI was cut short or never ran: the session it printed is kept for the next
// message, and the work so far is saved as at the end of a turn. A job given to another agent has
// no next turn here, so nothing is pushed.
func (mh *MessageHandler) finishStoppedTurn(
	jobData models.JobData,
	result *services.CLIAgentResult,
	runErr error,
) error {
	jobData.ClaudeSessionID = sessionIDAfterStop(jobData.ClaudeSessionID, result, runErr)
	log.Info("🛑 Turn of job %s stopped (session %q)", jobData.JobID, jobData.ClaudeSessionID)
	if jobData.ClaudeSessionID == "" {
		if err := mh.keepJobWithoutSession(jobData); err != nil {
			return err
		}
		if usesJobFolder(&jobData) {
			mh.saveUnfinishedWork(jobData)
			return &core.ErrTurnStopped{}
		}
		if mh.saveUnfinishedWork(jobData) {
			mh.setAsideBeforeRemoval(jobData, jobData.JobID)
		}
		if jobData.WorktreePath != "" {
			if err := mh.gitUseCase.CleanupJobWorktree(jobData.WorktreePath, jobData.BranchName); err != nil {
				log.Warn("⚠️ Failed to clean up the worktree of stopped job %s: %v", jobData.JobID, err)
			}
		}
		return &core.ErrTurnStopped{}
	}

	jobData.LastMessage = ""
	jobData.StartPayload = nil
	jobData.Status = models.JobStatusCompleted
	jobData.UpdatedAt = time.Now()
	if err := mh.appState.UpdateJobData(jobData.JobID, jobData); err != nil {
		return fmt.Errorf("failed to persist job state after stop: %w", err)
	}
	mh.saveUnfinishedWork(jobData)
	return &core.ErrTurnStopped{}
}

// saveUnfinishedWork is the save at the end of a turn, for a turn that was stopped, timed out or
// failed. It reports whether work that is not on GitHub is still in the folder.
func (mh *MessageHandler) saveUnfinishedWork(jobData models.JobData) (workLeft bool) {
	return mh.saveWorkAndLookUpPR(jobData, jobData.ProcessedMessageID, usecases.StoppedWorkCommitMessage)
}

func sessionIDAfterStop(known string, result *services.CLIAgentResult, runErr error) string {
	if result != nil && services.SessionIDIfKnown(result.SessionID) != "" {
		return result.SessionID
	}
	if stopped, ok := core.IsTurnStopped(runErr); ok && stopped.SessionID != "" {
		return stopped.SessionID
	}
	return known
}

// A turn stopped before its CLI printed a session id has nothing to resume. The job stays,
// without a session or worktree, so the next message starts it over in the same mode and
// with the same instructions. A job folder stays the job's, with what is in it: an open job keeps its layout.
func (mh *MessageHandler) keepJobWithoutSession(jobData models.JobData) error {
	if !usesJobFolder(&jobData) {
		jobData.BranchName = ""
		jobData.WorktreePath = ""
		jobData.Repos = nil
	}
	jobData.ClaudeSessionID = ""
	jobData.PullRequestID = "none"
	jobData.LastMessage = ""
	jobData.Status = models.JobStatusCompleted
	jobData.UpdatedAt = time.Now()
	if err := mh.appState.UpdateJobData(jobData.JobID, jobData); err != nil {
		return fmt.Errorf("failed to keep stopped job %s: %w", jobData.JobID, err)
	}
	return nil
}

// The stored message is what a reply to a job stopped before it had a session starts over from.
func jobDataForStart(start models.StartConversationPayload) models.JobData {
	startPayload, err := json.Marshal(start)
	if err != nil {
		log.Warn("⚠️ Failed to store the first message of stopped job %s: %v", start.JobID, err)
	}
	return models.JobData{
		StartPayload:       startPayload,
		JobID:              start.JobID,
		LastMessage:        start.Message,
		ProcessedMessageID: start.ProcessedMessageID,
		MessageLink:        plainLinkOrNone(start.JobID, start.MessageLink),
		Mode:               start.Mode,
		SystemPrompt:       start.SystemPrompt,
		ReasoningEffort:    start.ReasoningEffort,
		EffortModel:        start.ReasoningEffortModel,
		SessionTimeoutMs:   start.SessionTimeoutMs,
	}
}

// errLeftForPoller is a reply for a job this agent has no row for. A start built here would have no
// prompt and no mode, and the backend sends both when the poller offers it. So it stays unacked.
var errLeftForPoller = errors.New("reply left for the poller")

// The turn is registered before its handler prepares the worktree, so a stop that lands
// during the preparation still ends it.
func (mh *MessageHandler) runTurn(jobID, processedMessageID string, handle func(ctx context.Context) error) {
	mh.runSteerableTurn(jobID, processedMessageID, nil, handle)
}

// runSteerableTurn is runTurn for a turn that messages in queue may join. With a nil queue they wait.
func (mh *MessageHandler) runSteerableTurn(
	jobID, processedMessageID string, queue steerQueue, handle func(ctx context.Context) error,
) {
	if !mh.turns.enter() {
		// Unacked and still queued, so the backend offers it again and recovery runs it after the restart.
		log.Info("🔌 Shutting down, not starting the turn of message %s (job %s), left unacked for redelivery",
			processedMessageID, jobID)
		return
	}
	defer mh.turns.leave()
	defer mh.syncMemoryAfterTurn(jobID)
	turn := mh.turns.beginFed(jobID, mh.feedFrom(jobID, processedMessageID, queue))
	mh.idleReporter.Changed()
	err := handle(mh.watchForOpenedPullRequests(turn.feed.offer(turn.ctx), jobID))
	turn.feed.stop()
	defer turn.feed.giveBackUnsettled()
	stopPressed, unread := mh.turns.End(jobID, turn)
	turn.feed.release(unread)
	mh.idleReporter.Changed()
	if mh.turns.takeReleased(jobID) {
		defer mh.forgetJob(jobID)
	}
	if _, stopped := core.IsTurnStopped(err); stopped {
		log.Info("🛑 Answering the stop of job %s: stopped", jobID)
		steered := turn.feed.consumedIDs()
		mh.sendTurnStopped(jobID, processedMessageID, models.TurnStopOutcomeStopped, steered...)
		mh.finishTurnMessages(turn, processedMessageID, steered)
		return
	}
	if stopPressed {
		// The stop came after the CLI had finished, or the turn failed on its own; either way
		// the turn is reported as it went.
		log.Info("🛑 Answering the stop of job %s: not running (%v)", jobID, err)
		mh.sendTurnStopped(jobID, processedMessageID, models.TurnStopOutcomeNotRunning)
	}
	if errors.Is(err, errFolderNotSafe) {
		mh.tellTurnWaits(jobID, processedMessageID)
		return
	}
	if errors.Is(err, clients.ErrPullNotUndone) {
		mh.tellPullNotUndone(jobID, processedMessageID)
		return
	}
	if errors.Is(err, errLeftForPoller) || errors.Is(err, errJobStartWaits) {
		return
	}
	if err != nil && IsShuttingDown() {
		// A planned stop, not a failure: recovery reruns the turn after the restart.
		if errors.Is(err, clients.ErrStoppedForShutdown) {
			log.Info("🛑 Turn for job %s stopped for shutdown; it runs again after restart", jobID)
			return
		}
		log.Info("🔌 Turn of job %s ended during shutdown (%v), leaving it for recovery", jobID, err)
		return
	}
	steered := turn.feed.consumedIDs()
	if err != nil {
		mh.failTurn(threadError(err, turn.toldAboutWork.Load()), processedMessageID, jobID, steered, turn.slackTools.Load())
	}
	mh.finishTurnMessages(turn, processedMessageID, steered)
}

// failTurn stores the error, the failed job and every message the error covers in one write before anything is sent
// or acked. Written apart, a restart in between runs a message again that the thread was told had failed.
func (mh *MessageHandler) failTurn(turnErr error, processedMessageID, jobID string, steered []string, slackTools bool) {
	replies, files := mh.failedTurnReplies(turnErr, processedMessageID, jobID, steered, slackTools)
	err := mh.messageSender.QueueMessagesWith("cc_message", replies, files, func(entries []*models.OutboxMessage) error {
		return mh.appState.FailTurn(jobID, processedMessageID, entries, time.Now(), steered...)
	})
	if err == nil {
		log.Info("💾 Turn of message %s (job %s) failed: %v", processedMessageID, jobID, turnErr)
		return
	}
	log.Error("❌ Failed to record the failed turn of job %s, sending its error anyway: %v", jobID, err)
	mh.failInProgressJob(jobID, processedMessageID)
	for _, reply := range replies {
		mh.messageSender.QueueMessage("cc_message", reply)
	}
}

// failedTurnReplies is the turn's error, after a normal reply to the messages it answered before it failed.
func (mh *MessageHandler) failedTurnReplies(
	turnErr error, processedMessageID, jobID string, steered []string, slackTools bool,
) ([]any, []models.UnsentFile) {
	onlyError := []any{newSystemMessage(errorMessageText(turnErr), processedMessageID, jobID, steered)}
	var partly *core.ErrPartlyAnswered
	if !errors.As(turnErr, &partly) {
		return onlyError, nil
	}
	answered, failed := partly.Split(append([]string{processedMessageID}, steered...))
	if len(answered) == 0 || len(failed) == 0 {
		return onlyError, nil
	}
	answerID := core.NewID("msg")
	outbound := mh.collectOutboundFiles(jobID, answerID)
	answer := models.AssistantMessagePayload{
		JobID:              jobID,
		Message:            partly.Answer,
		ProcessedMessageID: answered[0],
		AttachmentIDs:      outbound.AttachmentIDs,
		SteeredMessageIDs:  answered[1:],
		SlackTools:         slackTools,
		SlackTurnUnchecked: slackTools,
	}
	answer.AddFileNotes(outbound.Notes)
	return []any{
		models.BaseMessage{ID: answerID, Type: models.MessageTypeAssistantMessage, Payload: answer},
		newSystemMessage(errorMessageText(turnErr), failed[0], jobID, failed[1:]),
	}, outbound.Unsent
}

// finishTurnMessages finishes the turn's own message and the ones that joined it and ended with it.
func (mh *MessageHandler) finishTurnMessages(turn *runningTurn, processedMessageID string, steered []string) {
	mh.finishMessages(append([]string{processedMessageID}, steered...)...)
	turn.feed.settle(steered)
}

// finishMessages runs once per turn, whatever its outcome. All are written as done before the first ack, so
// if an ack fails or nairid restarts, the poller acks the redelivery instead of rerunning it.
func (mh *MessageHandler) finishMessages(processedMessageIDs ...string) {
	ids := slices.DeleteFunc(slices.Clone(processedMessageIDs), func(id string) bool { return id == "" })
	if len(ids) == 0 {
		return
	}
	if err := mh.appState.FinishMessages(ids, time.Now()); err != nil {
		log.Error("❌ Failed to record messages %v as handled: %v", ids, err)
	}
	if mh.agentsApiClient == nil {
		return
	}
	for _, id := range ids {
		if err := mh.agentsApiClient.AckMessage(id); err != nil {
			log.Warn("⚠️ Failed to ack message %s: %v", id, err)
		}
	}
}

// WaitForTurns waits until every running turn has ended, its ack included, or ctx ends. It reports whether
// they all did.
func (mh *MessageHandler) WaitForTurns(ctx context.Context) bool {
	return mh.turns.waitIdle(ctx)
}

// RunningTurns is how many turns have not ended yet.
func (mh *MessageHandler) RunningTurns() int {
	return mh.turns.activeTurns()
}

var shuttingDown atomic.Bool

// MarkShuttingDown is called on SIGTERM or SIGINT, before anything is torn down. No turn starts after it.
func MarkShuttingDown() { shuttingDown.Store(true) }

func IsShuttingDown() bool { return shuttingDown.Load() }

// A turn that errors after marking its job in progress would otherwise keep the job's
// processor, and its worker slot, until the next message or the 25h idle sweep.
func (mh *MessageHandler) failInProgressJob(jobID, processedMessageID string) {
	failed, err := mh.appState.FailJobIfInProgress(jobID, processedMessageID)
	if err != nil {
		log.Error("❌ Failed to mark job %s as failed: %v", jobID, err)
		return
	}
	if failed {
		log.Info("💾 Marked job %s as failed after its turn errored", jobID)
	}
}

func (mh *MessageHandler) sendTurnStopped(jobID, processedMessageID, outcome string, steered ...string) {
	sessionID := ""
	if jobData, exists := mh.appState.GetJobData(jobID); exists {
		sessionID = jobData.ClaudeSessionID
	}
	stoppedMsg := models.BaseMessage{
		ID:   core.NewID("msg"),
		Type: models.MessageTypeTurnStopped,
		Payload: models.TurnStoppedPayload{
			JobID:              jobID,
			ProcessedMessageID: processedMessageID,
			Outcome:            outcome,
			SessionID:          sessionID,
			SteeredMessageIDs:  steered,
		},
	}
	mh.messageSender.QueueMessage("cc_message", stoppedMsg)
	log.Info("📤 Queued turn stopped message for job %s (outcome: %s, message ID: %s)", jobID, outcome, stoppedMsg.ID)
}
