package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"nairid/clients"
	"nairid/core"
	"nairid/core/log"
	"nairid/models"
	"nairid/services"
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
	if jobData, exists := mh.appState.GetJobData(jobID); exists && jobData.WorktreePath != "" {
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
				kept.StartedAt, kept.PullRequests = earlier.StartedAt, earlier.PullRequests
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
// message, and the partial work is committed (no Claude call, no PR) so the next turn starts
// from a clean tree. A job given to another agent has no next turn here, so nothing is pushed.
func (mh *MessageHandler) finishStoppedTurn(
	jobData models.JobData,
	result *services.CLIAgentResult,
	runErr error,
) error {
	jobData.ClaudeSessionID = sessionIDAfterStop(jobData.ClaudeSessionID, result, runErr)
	log.Info("🛑 Turn of job %s stopped (session %q)", jobData.JobID, jobData.ClaudeSessionID)
	if jobData.ClaudeSessionID == "" {
		if jobData.WorktreePath != "" {
			if err := mh.gitUseCase.CleanupJobWorktree(jobData.WorktreePath, jobData.BranchName); err != nil {
				log.Warn("⚠️ Failed to clean up the worktree of stopped job %s: %v", jobData.JobID, err)
			}
		}
		if err := mh.keepJobWithoutSession(jobData); err != nil {
			return err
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
	mh.saveUnfinishedWork(jobData, "Stopped, but saving the work so far failed")
	return &core.ErrTurnStopped{}
}

// saveUnfinishedWork keeps what a turn cut short left behind as a WIP commit on the job's branch,
// unless the job went to another agent. failurePrefix leads the notice posted when that fails.
func (mh *MessageHandler) saveUnfinishedWork(jobData models.JobData, failurePrefix string) {
	if jobData.Mode == models.AgentModeAsk || mh.turns.isReleased(jobData.JobID) {
		return
	}
	branch, err := mh.gitUseCase.CommitStoppedWork(jobData.WorktreePath, jobData.BranchName)
	if branch != jobData.BranchName {
		mh.storeJobBranch(jobData.JobID, branch)
	}
	if err == nil {
		return
	}
	log.Error("❌ Failed to save the work of job %s: %v", jobData.JobID, err)
	notice := fmt.Sprintf("%s: %v", failurePrefix, clients.RedactURLCredentials(err.Error()))
	if sendErr := mh.sendSystemMessage(notice, jobData.ProcessedMessageID, jobData.JobID); sendErr != nil {
		log.Error("❌ Failed to report the unsaved work of job %s: %v", jobData.JobID, sendErr)
	}
}

// moveWorkToPushableBranch moves a turn's work off a branch nairid may not push and stores the new
// branch on the job before anything is committed, so the work stays with the job if a later step
// fails. It returns the job's branch for the rest of the turn.
func (mh *MessageHandler) moveWorkToPushableBranch(jobID, jobBranch, worktreePath string) (string, error) {
	branch, err := mh.gitUseCase.MoveWorkToPushableBranch(worktreePath, jobBranch)
	if err != nil || branch == "" {
		return jobBranch, err
	}
	mh.storeJobBranch(jobID, branch)
	return branch, nil
}

func (mh *MessageHandler) storeJobBranch(jobID, branch string) {
	if _, err := mh.appState.SetJobBranchName(jobID, branch); err != nil {
		log.Error("❌ Failed to store branch %s on job %s: %v", branch, jobID, err)
	}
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
// with the same instructions.
func (mh *MessageHandler) keepJobWithoutSession(jobData models.JobData) error {
	jobData.BranchName = ""
	jobData.WorktreePath = ""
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
		MessageLink:        start.MessageLink,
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
	turn := mh.turns.Begin(jobID)
	err := handle(turn.ctx)
	stopPressed := mh.turns.End(jobID, turn)
	if mh.turns.takeReleased(jobID) {
		defer mh.forgetJob(jobID)
	}
	if _, stopped := core.IsTurnStopped(err); stopped {
		log.Info("🛑 Answering the stop of job %s: stopped", jobID)
		mh.sendTurnStopped(jobID, processedMessageID, models.TurnStopOutcomeStopped)
		mh.finishMessage(processedMessageID)
		return
	}
	if stopPressed {
		// The stop came after the CLI had finished, or the turn failed on its own; either way
		// the turn is reported as it went.
		log.Info("🛑 Answering the stop of job %s: not running (%v)", jobID, err)
		mh.sendTurnStopped(jobID, processedMessageID, models.TurnStopOutcomeNotRunning)
	}
	if errors.Is(err, errLeftForPoller) {
		return
	}
	if err != nil && IsShuttingDown() {
		// Most likely the CLI was killed with us; recovery reruns the turn after the restart.
		log.Info("🔌 Turn of job %s ended during shutdown (%v), leaving it for recovery", jobID, err)
		return
	}
	if err != nil {
		mh.failInProgressJob(jobID, processedMessageID)
		if sendErr := mh.sendErrorMessage(err, processedMessageID, jobID); sendErr != nil {
			log.Error("Failed to send error message: %v", sendErr)
		}
	}
	mh.finishMessage(processedMessageID)
}

// finishMessage runs once per turn, whatever its outcome. Done is written before the ack, so
// if the ack fails the poller acks the redelivery instead of rerunning it.
func (mh *MessageHandler) finishMessage(processedMessageID string) {
	if processedMessageID == "" {
		return
	}
	if err := mh.appState.FinishMessage(processedMessageID, time.Now()); err != nil {
		log.Error("❌ Failed to record message %s as handled: %v", processedMessageID, err)
	}
	if mh.agentsApiClient == nil {
		return
	}
	if err := mh.agentsApiClient.AckMessage(processedMessageID); err != nil {
		log.Warn("⚠️ Failed to ack message %s: %v", processedMessageID, err)
	}
}

var shuttingDown atomic.Bool

// MarkShuttingDown is called on SIGTERM or SIGINT, before anything is torn down.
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

func (mh *MessageHandler) sendTurnStopped(jobID, processedMessageID, outcome string) {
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
		},
	}
	mh.messageSender.QueueMessage("cc_message", stoppedMsg)
	log.Info("📤 Queued turn stopped message for job %s (outcome: %s, message ID: %s)", jobID, outcome, stoppedMsg.ID)
}
