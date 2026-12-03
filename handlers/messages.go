package handlers

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"nairid/clients"
	"nairid/core"
	"nairid/core/env"
	"nairid/core/log"
	"nairid/models"
	"nairid/services"
	"nairid/usecases"
	"nairid/utils"
)

// JobEvictor is the handler's view of the dispatcher's per-job channels: it can end a job's
// processor, empty its channel, and claim it for completion once nothing accepted for it is unfinished.
type JobEvictor interface {
	EvictJob(jobID string)
	DropQueuedMessages(jobID string) []models.BaseMessage
	ClaimCompletion(jobID string) bool
	ReleaseCompletion(jobID string)
}

type MessageHandler struct {
	claudeService   services.CLIAgent
	gitUseCase      *usecases.GitUseCase
	appState        *models.AppState
	envManager      *env.EnvManager
	messageSender   *MessageSender
	agentsApiClient *clients.AgentsApiClient
	jobEvictor      JobEvictor
	turns           *turnRegistry
	onNewJob        func()
	// The agent asks before it runs a command, so it cannot push or open PRs by itself.
	secureMode bool
	// Messages whose thread was told that their turn waits, so a retry does not tell again.
	waitingTold sync.Map
	// Set for an agent with two or more repos: its new jobs get a job folder.
	jobFolders JobFolderMaker
	// When each message of an agent with job folders first came.
	messagesSeen sync.Map
}

// SetSecureMode says whether the agent runs without permission to run commands unasked.
func (mh *MessageHandler) SetSecureMode(on bool) {
	mh.secureMode = on
}

func NewMessageHandler(
	claudeService services.CLIAgent,
	gitUseCase *usecases.GitUseCase,
	appState *models.AppState,
	envManager *env.EnvManager,
	messageSender *MessageSender,
	agentsApiClient *clients.AgentsApiClient,
) *MessageHandler {
	return &MessageHandler{
		claudeService:   claudeService,
		gitUseCase:      gitUseCase,
		appState:        appState,
		envManager:      envManager,
		messageSender:   messageSender,
		agentsApiClient: agentsApiClient,
		turns:           newTurnRegistry(),
	}
}

// SetJobEvictor sets the job evictor for the message handler.
// This must be called after both the MessageHandler and JobDispatcher are created.
func (mh *MessageHandler) SetJobEvictor(evictor JobEvictor) {
	mh.jobEvictor = evictor
}

// SetOnNewJob sets what runs when a new job starts, before its folder is made. It must not wait. Call it
// before the first message.
func (mh *MessageHandler) SetOnNewJob(onNewJob func()) {
	mh.onNewJob = onNewJob
}

// processAttachmentsForPrompt fetches attachments from API and returns file paths and formatted text
func (mh *MessageHandler) processAttachmentsForPrompt(
	attachmentIDs []string,
	sessionID string,
) (filePaths []string, appendText string, err error) {
	if len(attachmentIDs) == 0 {
		return nil, "", nil
	}

	var paths []string
	for _, attachmentID := range attachmentIDs {
		filePath, err := utils.FetchAndStoreAttachment(mh.agentsApiClient, attachmentID, sessionID)
		if err != nil {
			return nil, "", fmt.Errorf("failed to fetch and store attachment %s: %w", attachmentID, err)
		}
		paths = append(paths, filePath)
	}

	// Format attachment text
	attachmentText := utils.FormatAttachmentsText(paths)

	return paths, attachmentText, nil
}

// formatThreadContext creates a preamble for the prompt that includes previous messages from the thread
func (mh *MessageHandler) formatThreadContext(
	previousMessages []models.PreviousMessage,
	currentMessage string,
	currentAttachments []models.MessageAttachment,
	sessionID string,
) (fullPrompt string, allAttachmentPaths []string, err error) {
	if len(previousMessages) == 0 {
		// No thread context, just process current message attachments
		var attachmentText string
		var attachmentIDs []string
		for _, att := range currentAttachments {
			attachmentIDs = append(attachmentIDs, att.AttachmentID)
		}

		allAttachmentPaths, attachmentText, err = mh.processAttachmentsForPrompt(attachmentIDs, sessionID)
		if err != nil {
			return "", nil, fmt.Errorf("failed to process current message attachments: %w", err)
		}

		if attachmentText != "" {
			fullPrompt = currentMessage + "\n" + attachmentText
		} else {
			fullPrompt = currentMessage
		}
		return fullPrompt, allAttachmentPaths, nil
	}

	// Build thread context with previous messages
	var builder strings.Builder
	builder.WriteString("THREAD CONTEXT: You are being asked to respond in the context of an ongoing conversation thread. ")
	builder.WriteString("Below are the previous messages in this thread for context, followed by the latest message you should respond to.\n\n")

	// Add previous messages
	builder.WriteString("Previous messages in thread:\n")
	builder.WriteString("---\n")

	for i, prevMsg := range previousMessages {
		fmt.Fprintf(&builder, "Message %d:\n", i+1)
		builder.WriteString(prevMsg.Message)
		builder.WriteString("\n")

		// Process attachments for previous messages
		if len(prevMsg.Attachments) > 0 {
			var prevAttachmentIDs []string
			for _, att := range prevMsg.Attachments {
				prevAttachmentIDs = append(prevAttachmentIDs, att.AttachmentID)
			}

			prevPaths, prevAttachmentText, err := mh.processAttachmentsForPrompt(prevAttachmentIDs, sessionID)
			if err != nil {
				return "", nil, fmt.Errorf("failed to process attachments for previous message %d: %w", i+1, err)
			}

			if prevAttachmentText != "" {
				builder.WriteString(prevAttachmentText)
			}

			allAttachmentPaths = append(allAttachmentPaths, prevPaths...)
		}

		builder.WriteString("\n")
	}

	builder.WriteString("---\n\n")

	// Add current message
	builder.WriteString("LATEST MESSAGE (respond to this):\n")
	builder.WriteString(currentMessage)
	builder.WriteString("\n")

	// Process current message attachments
	if len(currentAttachments) > 0 {
		var currentAttachmentIDs []string
		for _, att := range currentAttachments {
			currentAttachmentIDs = append(currentAttachmentIDs, att.AttachmentID)
		}

		currentPaths, currentAttachmentText, err := mh.processAttachmentsForPrompt(currentAttachmentIDs, sessionID)
		if err != nil {
			return "", nil, fmt.Errorf("failed to process current message attachments: %w", err)
		}

		if currentAttachmentText != "" {
			builder.WriteString(currentAttachmentText)
		}

		allAttachmentPaths = append(allAttachmentPaths, currentPaths...)
	}

	builder.WriteString("\n")
	builder.WriteString("Please respond to the LATEST MESSAGE above, using the previous messages as context only if they are relevant to your response.")

	return builder.String(), allAttachmentPaths, nil
}

func (mh *MessageHandler) HandleMessage(msg models.BaseMessage) {
	switch msg.Type {
	case models.MessageTypeStartConversation:
		var payload models.StartConversationPayload
		if err := unmarshalPayload(msg.Payload, &payload); err != nil {
			log.Error("Failed to unmarshal StartConversationPayload: %v", err)
			return
		}
		mh.runTurn(payload.JobID, payload.ProcessedMessageID, func(ctx context.Context) error {
			return mh.handleStartConversation(ctx, msg)
		})
	case models.MessageTypeUserMessage:
		var payload models.UserMessagePayload
		if err := unmarshalPayload(msg.Payload, &payload); err != nil {
			log.Error("Failed to unmarshal UserMessagePayload: %v", err)
			return
		}
		mh.runTurn(payload.JobID, payload.ProcessedMessageID, func(ctx context.Context) error {
			return mh.handleUserMessage(ctx, msg)
		})
	case models.MessageTypeCheckIdleJobs:
		if err := mh.handleCheckIdleJobs(msg); err != nil {
			log.Info("❌ Error handling CheckIdleJobs message: %v", err)
		}
	case models.MessageTypeStopTurn:
		if err := mh.handleStopTurn(msg); err != nil {
			log.Error("❌ Error handling StopTurn message: %v", err)
		}
	default:
		log.Info("⚠️ Unhandled message type: %s", msg.Type)
	}
}

// finishTurnWithReply stores the reply and the finished job in one write, then sends the reply.
// After a crash either both are on disk and the reply goes out once, or neither is and the turn
// runs again. The reply is sent even if the write fails, since memory holds the same state.
func (mh *MessageHandler) finishTurnWithReply(job models.JobData, reply models.BaseMessage) error {
	return mh.messageSender.QueueMessageWith("cc_message", reply, func(entry *models.OutboxMessage) error {
		return mh.appState.CompleteTurn(job, entry, time.Now())
	})
}

func (mh *MessageHandler) handleStartConversation(turnCtx context.Context, msg models.BaseMessage) error {
	log.Info("📋 Starting to handle start conversation message")
	var payload models.StartConversationPayload
	if err := unmarshalPayload(msg.Payload, &payload); err != nil {
		log.Info("❌ Failed to unmarshal start conversation payload: %v", err)
		return fmt.Errorf("failed to unmarshal start conversation payload: %w", err)
	}

	// A start would replace the job's branch and session and lose its work, so a job that already has a
	// session continues it, as recovery does. A job whose worktree or branch is gone starts fresh.
	if jobData, exists := mh.appState.GetJobData(payload.JobID); exists && jobData.ClaudeSessionID != "" &&
		mh.jobWorkspaceExists(jobData) {
		log.Warn("⚠️ Job %s already has a session; handling start %s as a reply", payload.JobID, payload.ProcessedMessageID)
		return mh.handleUserMessage(turnCtx, models.BaseMessage{
			ID:   msg.ID,
			Type: models.MessageTypeUserMessage,
			Payload: models.UserMessagePayload{
				JobID:              payload.JobID,
				Message:            payload.Message,
				ProcessedMessageID: payload.ProcessedMessageID,
				MessageLink:        payload.MessageLink,
				Attachments:        payload.Attachments,
				PreviousMessages:   payload.PreviousMessages,
				SenderMetadata:     payload.SenderMetadata,
				SessionTimeoutMs:   payload.SessionTimeoutMs,
			},
		})
	}

	// A job that starts over keeps what its thread was already told.
	previous, _ := mh.appState.GetJobData(payload.JobID)
	if usesJobFolder(previous) && mh.appState.GetRepositoryContext().IsRepoMode {
		if keepErr := mh.keepWorkInJobFolderRepos(*previous); keepErr != nil {
			log.Warn("⏸️ Job %s waits: %v", payload.JobID, keepErr)
			return keepErr
		}
		if job, exists := mh.appState.GetJobData(payload.JobID); exists {
			previous = job
		}
	}
	secureModeTold := previous != nil && previous.SecureModeTold
	outsideFilesTold := previous != nil && previous.OutsideFilesTold

	var inJobFolder *jobFolderStart
	if mh.startsInJobFolder(previous) {
		var err error
		if inJobFolder, err = mh.startInJobFolder(payload, previous); inJobFolder == nil {
			return err
		}
		defer inJobFolder.done()
	}

	// Send processing message notification that agent is starting to process
	if err := mh.sendProcessingMessage(payload.ProcessedMessageID, payload.JobID); err != nil {
		log.Info("❌ Failed to send processing message notification: %v", err)
		return fmt.Errorf("failed to send processing message notification: %w", err)
	}

	log.Info("🚀 Starting new conversation for job %s (message %d chars)", payload.JobID, len(payload.Message))
	if mh.onNewJob != nil && inJobFolder == nil {
		mh.onNewJob()
	}

	// Prepare Git environment for new conversation - FAIL if this doesn't work
	// Use worktrees if MAX_CONCURRENCY > 1 for concurrent job processing
	var branchName, worktreePath string
	var jobRepos []models.JobRepo
	var err error

	if inJobFolder != nil {
		log.Info("📁 Job %s works in its job folder %s", payload.JobID, inJobFolder.folder)
		branchName, worktreePath, jobRepos = inJobFolder.branchName, inJobFolder.folder, inJobFolder.repos
	} else if mh.gitUseCase.ShouldUseWorktrees() {
		log.Info("🌳 Using worktree mode for concurrent job processing")
		branchName, worktreePath, err = mh.gitUseCase.PrepareForNewConversationWithWorktree(payload.JobID, payload.Message)
	} else if keepErr := mh.keepWorkInSharedClone(); keepErr != nil {
		log.Warn("⏸️ Job %s waits: %v", payload.JobID, keepErr)
		return keepErr
	} else {
		branchName, err = mh.gitUseCase.PrepareForNewConversation(payload.Message)
		if err == nil {
			mh.bringBackJobWork(models.JobData{JobID: payload.JobID, Mode: payload.Mode}, payload.ProcessedMessageID)
		}
	}

	if err != nil {
		log.Error("❌ Failed to prepare Git environment: %v", err)
		return fmt.Errorf("failed to prepare Git environment: %w", err)
	}

	repoContext := mh.appState.GetRepositoryContext()
	toolFolder := jobFolder(worktreePath, repoContext)

	// Refresh environment variables before starting conversation
	if err := mh.envManager.Reload(); err != nil {
		log.Error("❌ Failed to refresh environment variables: %v", err)
		return fmt.Errorf("failed to refresh environment variables: %w", err)
	}
	log.Info("🔄 Refreshed environment variables before starting conversation")

	// The conversation keeps the level it was started with; every turn resolves it again from JobData.
	reasoningEffort := effortForTurn(payload.JobID, payload.ReasoningEffort, payload.ReasoningEffortModel, mh.claudeService.Model())
	sessionTimeout := timeoutForTurn(payload.JobID, payload.SessionTimeoutMs)

	startPayload, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to store the first message: %w", err)
	}

	startedAt := time.Now()
	var pullRequests []models.JobPullRequest
	earlier, _ := mh.appState.GetJobData(payload.JobID)
	if earlier != nil {
		if !earlier.StartedAt.IsZero() {
			startedAt = earlier.StartedAt
		}
		pullRequests = earlier.PullRequests
	}
	rules := TurnRules(TurnRulesInput{
		Mode:          payload.Mode,
		HasRepository: repoContext.IsRepoMode,
		MessageLink:   payload.MessageLink,
		OpenPRURL:     openPullRequestURL(earlier),
		Repos:         jobRepos,
	})
	sessionHasRules := rulesInNewSessionPrompt(mh.claudeService.AgentName(), rules)

	// Persist job state with message BEFORE calling Claude
	// This enables crash recovery and future reprocessing
	if err := mh.appState.UpdateJobData(payload.JobID, models.JobData{
		JobID:              payload.JobID,
		BranchName:         branchName,
		WorktreePath:       worktreePath, // Will be empty if not using worktrees
		ClaudeSessionID:    "",           // No session yet
		SessionInJobFolder: toolFolder != "",
		SessionHasRules:    sessionHasRules,
		SecureModeTold:     secureModeTold,
		OutsideFilesTold:   outsideFilesTold,
		PullRequestID:      "",
		LastMessage:        payload.Message,
		ProcessedMessageID: payload.ProcessedMessageID,
		MessageLink:        payload.MessageLink,
		Status:             models.JobStatusInProgress,
		Mode:               payload.Mode,
		ReasoningEffort:    payload.ReasoningEffort,
		EffortModel:        payload.ReasoningEffortModel,
		SessionTimeoutMs:   payload.SessionTimeoutMs,
		StartPayload:       startPayload,
		UpdatedAt:          time.Now(),
		StartedAt:          startedAt,
		PullRequests:       pullRequests,
		Repos:              jobRepos,
		UnsavedWork:        workMayBeUnsaved(payload.Mode, repoContext),
		LastTurnAt:         time.Now(),
	}); err != nil {
		log.Error("❌ Failed to persist job state before Claude call: %v", err)
		return fmt.Errorf("failed to persist job state before Claude call: %w", err)
	}
	log.Info("💾 Persisted job state with in_progress status before calling Claude")

	// Remove from queued messages now that we're processing
	if err := mh.appState.RemoveQueuedMessage(payload.ProcessedMessageID); err != nil {
		log.Warn("⚠️ Failed to remove queued message %s: %v", payload.ProcessedMessageID, err)
		// Don't fail - message will be deduplicated during recovery
	}

	// Create outbound attachments directory for this job
	outboundAttachmentsDir, outboundDirErr := env.GetOutboundAttachmentsDir(payload.JobID)
	if outboundDirErr != nil {
		log.Error("\u274c Failed to create outbound attachments directory: %v", outboundDirErr)
		outboundAttachmentsDir = ""
	}

	// Get appropriate system prompt based on agent type and mode
	// If the backend provided a custom system prompt, use it as base and append dynamic sections
	// Otherwise, fall back to the built-in defaults
	var systemPrompt string
	if payload.SystemPrompt != "" {
		systemPrompt = AppendRepoContext(payload.SystemPrompt, repoContext, worktreePath, jobRepos)
		systemPrompt = AppendOutboundAttachmentInstructions(systemPrompt, outboundAttachmentsDir)
		systemPrompt = AppendModeInstructions(systemPrompt, payload.Mode)
	} else {
		systemPrompt = GetClaudeSystemPrompt(payload.Mode, repoContext, worktreePath, jobRepos)
		if mh.claudeService.AgentName() == "cursor" {
			systemPrompt = GetCursorSystemPrompt(payload.Mode, repoContext, worktreePath, jobRepos)
		}
		systemPrompt = AppendOutboundAttachmentInstructions(systemPrompt, outboundAttachmentsDir)
	}

	// Process thread context (previous messages) and attachments
	attachmentSessionID := fmt.Sprintf("job_%s", payload.JobID)

	finalPrompt, attachmentPaths, err := mh.formatThreadContext(
		payload.PreviousMessages,
		payload.Message,
		payload.Attachments,
		attachmentSessionID,
	)
	if err != nil {
		log.Error("❌ Failed to format thread context: %v", err)
		return fmt.Errorf("failed to format thread context: %w", err)
	}

	if len(attachmentPaths) > 0 {
		log.Info("✅ Processed %d attachments: %v", len(attachmentPaths), attachmentPaths)
	}

	if len(payload.PreviousMessages) > 0 {
		log.Info("📝 Formatted thread context with %d previous messages", len(payload.PreviousMessages))
	}

	// Prepend sender metadata if available
	finalPrompt = prependSenderMetadata(finalPrompt, payload.SenderMetadata)
	finalPrompt, systemPrompt = withTurnRules(finalPrompt, systemPrompt, rules, sessionHasRules)

	// Start Claude session with progress streaming
	progressEmitter := services.ProgressEmitter(func(progress models.AgentProgressPayload) {
		progress.JobID = payload.JobID
		progress.ProcessedMessageID = payload.ProcessedMessageID
		progressMsg := models.BaseMessage{
			ID:      core.NewID("prg"),
			Type:    models.MessageTypeAgentProgress,
			Payload: progress,
		}
		mh.messageSender.QueueProgressMessage("cc_message", progressMsg)
	})

	var claudeResult *services.CLIAgentResult
	if worktreePath != "" {
		log.Info("🌳 Starting Claude session in worktree: %s", worktreePath)
	}
	claudeResult, err = mh.claudeService.StartNewConversationWithProgress(toolContext(turnCtx, jobRepos, worktreePath), finalPrompt, systemPrompt, toolFolder, reasoningEffort, sessionTimeout, progressEmitter)
	if turnCtx.Err() != nil {
		stoppedJob := jobDataForStart(payload)
		stoppedJob.BranchName = branchName
		stoppedJob.WorktreePath = worktreePath
		stoppedJob.SessionInJobFolder = toolFolder != ""
		stoppedJob.SessionHasRules = sessionHasRules
		stoppedJob.SecureModeTold = secureModeTold
		stoppedJob.OutsideFilesTold = outsideFilesTold
		stoppedJob.StartedAt = startedAt
		stoppedJob.PullRequests = pullRequests
		stoppedJob.Repos = jobRepos
		stoppedJob.UnsavedWork = workMayBeUnsaved(payload.Mode, repoContext)
		stoppedJob.LastTurnAt = time.Now()
		return mh.finishStoppedTurn(stoppedJob, claudeResult, err)
	}

	if err != nil {
		// runTurn posts the returned error to the thread; posting it here too showed it twice.
		log.Info("❌ Error starting %s session: %v", mh.claudeService.AgentName(), err)

		// The CLI most likely died with us. Stay in progress so the restart runs the first message again.
		if IsShuttingDown() {
			return fmt.Errorf("error starting %s session: %w", mh.claudeService.AgentName(), err)
		}

		// Mark job as failed so the processor goroutine can exit and free up a worker slot
		failedJob := models.JobData{
			JobID:              payload.JobID,
			BranchName:         branchName,
			WorktreePath:       worktreePath,
			SessionInJobFolder: toolFolder != "",
			SessionHasRules:    sessionHasRules,
			SecureModeTold:     secureModeTold,
			OutsideFilesTold:   outsideFilesTold,
			ClaudeSessionID:    sessionLeftByTimeout(err),
			PullRequestID:      "",
			ProcessedMessageID: payload.ProcessedMessageID,
			MessageLink:        payload.MessageLink,
			Status:             models.JobStatusFailed,
			Mode:               payload.Mode,
			ReasoningEffort:    payload.ReasoningEffort,
			EffortModel:        payload.ReasoningEffortModel,
			SessionTimeoutMs:   payload.SessionTimeoutMs,
			UpdatedAt:          time.Now(),
			StartedAt:          startedAt,
			PullRequests:       pullRequests,
			Repos:              jobRepos,
			UnsavedWork:        workMayBeUnsaved(payload.Mode, repoContext),
			LastTurnAt:         time.Now(),
		}
		if failedJob.ClaudeSessionID == "" {
			failedJob.StartPayload = startPayload
		}
		if updateErr := mh.appState.UpdateJobData(payload.JobID, failedJob); updateErr != nil {
			log.Error("❌ Failed to mark job as failed: %v", updateErr)
		} else {
			log.Info("💾 Marked job %s as failed due to Claude session error", payload.JobID)
		}
		mh.saveUnfinishedWork(failedJob)

		return fmt.Errorf("error starting %s session: %w", mh.claudeService.AgentName(), err)
	}

	// Upload outbound attachments if the agent produced any files
	var attachmentIDs []string
	outboundFiles, scanErr := utils.ScanOutboundAttachments(payload.JobID)
	if scanErr != nil {
		log.Warn("Failed to scan outbound attachments for job %s: %v", payload.JobID, scanErr)
	} else if len(outboundFiles) > 0 {
		log.Info("Found %d outbound attachment(s) for job %s, uploading...", len(outboundFiles), payload.JobID)
		uploadedIDs, uploadErr := utils.UploadOutboundAttachments(mh.agentsApiClient, payload.JobID)
		if uploadErr != nil {
			log.Warn("Failed to upload outbound attachments for job %s: %v", payload.JobID, uploadErr)
		} else {
			attachmentIDs = uploadedIDs
			log.Info("Uploaded %d outbound attachment(s) for job %s: %v", len(attachmentIDs), payload.JobID, attachmentIDs)
		}

		if clearErr := utils.ClearOutboundAttachments(payload.JobID); clearErr != nil {
			log.Warn("Failed to clear outbound attachments for job %s: %v", payload.JobID, clearErr)
		}
	}

	// Send assistant response back first
	assistantPayload := models.AssistantMessagePayload{
		JobID:              payload.JobID,
		Message:            claudeResult.Output,
		ProcessedMessageID: payload.ProcessedMessageID,
		AttachmentIDs:      attachmentIDs,
	}
	applyUsageToAssistantPayload(&assistantPayload, claudeResult.Usage)

	assistantMsg := models.BaseMessage{
		ID:      core.NewID("msg"),
		Type:    models.MessageTypeAssistantMessage,
		Payload: assistantPayload,
	}
	completedJob := models.JobData{
		JobID:              payload.JobID,
		BranchName:         branchName,
		WorktreePath:       worktreePath, // Preserve worktree path for concurrent job mode
		SessionInJobFolder: toolFolder != "",
		SessionHasRules:    sessionHasRules,
		SecureModeTold:     secureModeTold,
		OutsideFilesTold:   outsideFilesTold,
		ClaudeSessionID:    claudeResult.SessionID,
		ProcessedMessageID: payload.ProcessedMessageID,
		MessageLink:        payload.MessageLink,
		Status:             models.JobStatusCompleted,
		Mode:               payload.Mode,
		ReasoningEffort:    payload.ReasoningEffort,
		EffortModel:        payload.ReasoningEffortModel,
		SessionTimeoutMs:   payload.SessionTimeoutMs,
		UpdatedAt:          time.Now(),
		StartedAt:          startedAt,
		PullRequests:       pullRequests,
		Repos:              jobRepos,
		UnsavedWork:        workMayBeUnsaved(payload.Mode, repoContext),
		LastTurnAt:         time.Now(),
	}
	if claudeResult.SessionID == "" {
		completedJob.StartPayload = startPayload
	}
	if err := mh.finishTurnWithReply(completedJob, assistantMsg); err != nil {
		log.Error("❌ Failed to persist final job state: %v", err)
		return fmt.Errorf("failed to persist final job state: %w", err)
	}
	log.Info("🤖 Queued assistant response (message ID: %s, attachments: %d)", assistantMsg.ID, len(attachmentIDs))
	log.Info("💾 Persisted final job state with completed status")

	// runTurn acks the message and takes it off the recovery queue. Follow-ups waiting behind
	// this turn stay queued so a restart still runs them.

	// Add delay to ensure git activity message comes after assistant message
	time.Sleep(200 * time.Millisecond)
	mh.saveWorkAndLookUpPR(completedJob, payload.ProcessedMessageID, usecases.SavedWorkCommitMessage)

	log.Info("📋 Completed successfully - handled start conversation message")
	return nil
}

// jobWorkspaceExists reports whether a reply could run in the job's worktree or branch. It checks what
// recovery checks, so a job swept from disk is not continued.
func (mh *MessageHandler) jobWorkspaceExists(job *models.JobData) bool {
	if usesJobFolder(job) {
		return usecases.JobReposExist(job.Repos)
	}
	if !mh.appState.GetRepositoryContext().IsRepoMode {
		return true
	}
	if job.WorktreePath != "" {
		return mh.gitUseCase.WorktreeExists(job.WorktreePath)
	}
	// When git cannot tell, the job is kept: a fresh start would overwrite it.
	exists, err := mh.gitUseCase.BranchExists(job.BranchName)
	return err != nil || exists
}

func (mh *MessageHandler) handleUserMessage(turnCtx context.Context, msg models.BaseMessage) error {
	log.Info("📋 Starting to handle user message")
	var payload models.UserMessagePayload
	if err := unmarshalPayload(msg.Payload, &payload); err != nil {
		log.Info("❌ Failed to unmarshal user message payload: %v", err)
		return fmt.Errorf("failed to unmarshal user message payload: %w", err)
	}

	// Get the current job data to retrieve the Claude session ID and branch
	jobData, exists := mh.appState.GetJobData(payload.JobID)
	if !exists {
		log.Info("⚠️ JobID %s not found in AppState, leaving message %s to the poller", payload.JobID, payload.ProcessedMessageID)
		return errLeftForPoller
	}
	if usesJobFolder(jobData) && !mh.jobFolderCanGoOn(jobData) {
		return mh.endJobFolderJob(payload.JobID)
	}

	// Send processing message notification that agent is starting to process
	if err := mh.sendProcessingMessage(payload.ProcessedMessageID, payload.JobID); err != nil {
		log.Info("❌ Failed to send processing message notification: %v", err)
		return fmt.Errorf("failed to send processing message notification: %w", err)
	}

	log.Info("💬 Continuing conversation for job %s (message %d chars)", payload.JobID, len(payload.Message))

	if jobData.ClaudeSessionID == "" {
		// The first turn failed or was stopped before the CLI made a session. Start over so
		// the agent starts a fresh Claude session instead of failing.
		log.Info("⚠️ No Claude session ID for job %s, upgrading to start_conversation", payload.JobID)

		startPayloadBytes, marshalErr := json.Marshal(startPayloadForUnstartedJob(payload, jobData))
		if marshalErr != nil {
			return fmt.Errorf("failed to marshal start_conversation payload: %w", marshalErr)
		}

		startMsg := models.BaseMessage{
			ID:      msg.ID,
			Type:    models.MessageTypeStartConversation,
			Payload: json.RawMessage(startPayloadBytes),
		}
		return mh.handleStartConversation(turnCtx, startMsg)
	}

	sessionID := jobData.ClaudeSessionID

	// Get repository context to check if we're in repo mode
	repoContext := mh.appState.GetRepositoryContext()

	// Assert that BranchName is never empty (only in repo mode)
	keepFolder := false
	if repoContext.IsRepoMode && usesJobFolder(jobData) {
		// Each repo folder stays as the agent left it: nothing in the job folder is reset or pulled.
		if keepErr := mh.keepWorkInJobFolderRepos(*jobData); keepErr != nil {
			log.Warn("⏸️ Job %s waits: %v", payload.JobID, keepErr)
			return keepErr
		}
		if job, exists := mh.appState.GetJobData(payload.JobID); exists {
			jobData = job
		}
		jobData.Repos = reposForTurn(jobData.Repos)
		keepFolder = true
	} else if repoContext.IsRepoMode {
		utils.AssertInvariant(jobData.BranchName != "", "BranchName must not be empty for job "+payload.JobID)

		// Handle worktree mode vs regular branch mode
		var keepErr error
		if jobData.WorktreePath != "" {
			keepFolder, keepErr = mh.keepWorkInJobFolder(*jobData)
		} else {
			keepErr = mh.keepWorkInSharedClone()
		}
		if keepErr != nil {
			log.Warn("⏸️ Job %s waits: %v", payload.JobID, keepErr)
			return keepErr
		}
		if job, exists := mh.appState.GetJobData(payload.JobID); exists {
			jobData = job
		}
		if keepFolder {
			log.Warn("⚠️ The folder of job %s holds work that could not be saved; it stays as it is for this turn", payload.JobID)
		} else if jobData.WorktreePath != "" {
			// Worktree mode: prepare the existing worktree for continuing the job
			log.Info("🌳 Using worktree mode for job: %s", jobData.WorktreePath)
			if err := mh.gitUseCase.PrepareWorktreeForJob(jobData.WorktreePath, jobData.BranchName); err != nil {
				// Check if error is due to remote branch being deleted
				if strings.Contains(err.Error(), "remote branch deleted") {
					log.Warn("⚠️ Remote branch deleted for job %s in worktree - abandoning job", payload.JobID)

					// Cleanup worktree and abandon job
					cleanupErr := mh.gitUseCase.CleanupJobWorktree(jobData.WorktreePath, jobData.BranchName)
					abandonErr := mh.appState.RemoveJob(payload.JobID)

					var systemMessage string
					if cleanupErr != nil || abandonErr != nil {
						systemMessage = fmt.Sprintf("Job failed: Remote branch '%s' was deleted (likely merged), but cleanup failed. Please check repository state.", jobData.BranchName)
					} else {
						systemMessage = fmt.Sprintf("Job abandoned: Remote branch '%s' was deleted (likely merged). Please start a new conversation.", jobData.BranchName)
					}

					systemErr := mh.sendSystemMessage(systemMessage, payload.ProcessedMessageID, payload.JobID)
					if systemErr != nil {
						log.Error("❌ Failed to send system message for abandoned job: %v", systemErr)
					}

					return fmt.Errorf("job abandoned: remote branch deleted")
				}

				log.Error("❌ Failed to prepare worktree for job: %v", err)
				return fmt.Errorf("failed to prepare worktree for job: %w", err)
			}
			log.Info("✅ Successfully prepared worktree for job: %s", jobData.WorktreePath)
		} else {
			// Regular branch mode: switch to the job's branch before continuing
			if err := mh.gitUseCase.SwitchToJobBranch(jobData.BranchName); err != nil {
				log.Error("❌ Failed to switch to job branch %s: %v", jobData.BranchName, err)
				return fmt.Errorf("failed to switch to job branch %s: %w", jobData.BranchName, err)
			}
			log.Info("✅ Successfully switched to job branch: %s", jobData.BranchName)
		}
	}

	// Pull latest changes before continuing conversation (only in non-worktree mode)
	// In worktree mode, PrepareWorktreeForJob already pulls latest changes
	if jobData.WorktreePath == "" {
		if err := mh.gitUseCase.PullLatestChanges(); err != nil {
			// Check if error is due to remote branch being deleted
			if strings.Contains(err.Error(), "remote branch deleted") {
				log.Warn("⚠️ Remote branch deleted for job %s - abandoning job and cleaning up", payload.JobID)

				// Abandon the job and cleanup
				abandonErr := mh.gitUseCase.AbandonJobAndCleanup(payload.JobID, jobData.BranchName)

				// Send system message to notify user (try even if cleanup fails)
				var systemMessage string
				if abandonErr != nil {
					systemMessage = fmt.Sprintf("Job failed: Remote branch '%s' was deleted (likely merged), but cleanup failed: %v. Please check repository state.", jobData.BranchName, abandonErr)
				} else {
					systemMessage = fmt.Sprintf("Job abandoned: Remote branch '%s' was deleted (likely merged). Please start a new conversation.", jobData.BranchName)
				}

				systemErr := mh.sendSystemMessage(systemMessage, payload.ProcessedMessageID, payload.JobID)
				if systemErr != nil {
					log.Error("❌ Failed to send system message for abandoned job: %v", systemErr)
				}

				// Return the cleanup error if it occurred, otherwise return abandoned error
				if abandonErr != nil {
					log.Error("❌ Failed to abandon job and cleanup: %v", abandonErr)
					return fmt.Errorf("failed to abandon job: %w", abandonErr)
				}

				return fmt.Errorf("job abandoned: remote branch deleted")
			}

			log.Error("❌ Failed to pull latest changes: %v", err)
			return fmt.Errorf("failed to pull latest changes: %w", err)
		}
		log.Info("✅ Pulled latest changes from remote")
	}
	if repoContext.IsRepoMode && !keepFolder {
		mh.bringBackJobWork(*jobData, payload.ProcessedMessageID)
	}

	// Refresh environment variables before continuing conversation
	if err := mh.envManager.Reload(); err != nil {
		log.Error("❌ Failed to refresh environment variables: %v", err)
		return fmt.Errorf("failed to refresh environment variables: %w", err)
	}
	log.Info("🔄 Refreshed environment variables before continuing conversation")

	// A value on the message is the agent's current setting; it replaces the stored one.
	sessionTimeoutMs := latestSessionTimeoutMs(payload.SessionTimeoutMs, jobData.SessionTimeoutMs)

	// Persist updated message BEFORE calling Claude
	// This enables crash recovery and future reprocessing
	if err := mh.appState.UpdateJobData(payload.JobID, models.JobData{
		JobID:              payload.JobID,
		BranchName:         jobData.BranchName,
		WorktreePath:       jobData.WorktreePath, // Preserve worktree path
		SessionInJobFolder: jobData.SessionInJobFolder,
		SessionHasRules:    jobData.SessionHasRules,
		SecureModeTold:     jobData.SecureModeTold,
		OutsideFilesTold:   jobData.OutsideFilesTold,
		ClaudeSessionID:    jobData.ClaudeSessionID,
		PullRequestID:      jobData.PullRequestID,
		LastMessage:        payload.Message,
		ProcessedMessageID: payload.ProcessedMessageID,
		MessageLink:        payload.MessageLink,
		Status:             models.JobStatusInProgress,
		Mode:               jobData.Mode,
		ReasoningEffort:    jobData.ReasoningEffort,
		EffortModel:        jobData.EffortModel,
		SessionTimeoutMs:   sessionTimeoutMs,
		UpdatedAt:          time.Now(),
		StartedAt:          jobData.StartedAt,
		PullRequests:       jobData.PullRequests,
		Repos:              jobData.Repos,
		UnsavedWork:        workMayBeUnsaved(jobData.Mode, repoContext),
		LastTurnAt:         time.Now(),
	}); err != nil {
		log.Error("❌ Failed to persist job state before Claude call: %v", err)
		return fmt.Errorf("failed to persist job state before Claude call: %w", err)
	}
	log.Info("💾 Persisted job state with in_progress status before calling Claude")

	// Remove from queued messages now that we're processing
	if err := mh.appState.RemoveQueuedMessage(payload.ProcessedMessageID); err != nil {
		log.Warn("⚠️ Failed to remove queued message %s: %v", payload.ProcessedMessageID, err)
		// Don't fail - message will be deduplicated during recovery
	}

	// A reply carries previous messages only when it is a start for a job this agent already has, such as a
	// task switched back to it: the thread then holds turns its session never saw.
	attachmentSessionID := fmt.Sprintf("job_%s", payload.JobID)
	finalPrompt, attachmentPaths, err := mh.formatThreadContext(
		payload.PreviousMessages,
		payload.Message,
		payload.Attachments,
		attachmentSessionID,
	)
	if err != nil {
		log.Error("❌ Failed to process attachments: %v", err)
		return fmt.Errorf("failed to process attachments: %w", err)
	}

	if len(attachmentPaths) > 0 {
		log.Info("✅ Processed %d attachments: %v", len(attachmentPaths), attachmentPaths)
	}
	// Prepend sender metadata if available
	finalPrompt = prependSenderMetadata(finalPrompt, payload.SenderMetadata)

	// Build outbound attachment system prompt for this job
	outboundAttachmentsDir, outboundDirErr := env.GetOutboundAttachmentsDir(payload.JobID)
	if outboundDirErr != nil {
		log.Error("Failed to get outbound attachments directory: %v", outboundDirErr)
		outboundAttachmentsDir = ""
	}
	systemPrompt := BuildOutboundAttachmentSystemPrompt(outboundAttachmentsDir)
	rules := TurnRules(TurnRulesInput{
		Mode:          jobData.Mode,
		HasRepository: repoContext.IsRepoMode,
		MessageLink:   payload.MessageLink,
		OpenPRURL:     openPullRequestURL(jobData),
		Repos:         jobData.Repos,
	})
	finalPrompt, systemPrompt = withTurnRules(finalPrompt, systemPrompt, rules, jobData.SessionHasRules)

	// Continue Claude session with progress streaming
	progressEmitter := services.ProgressEmitter(func(progress models.AgentProgressPayload) {
		progress.JobID = payload.JobID
		progress.ProcessedMessageID = payload.ProcessedMessageID
		progressMsg := models.BaseMessage{
			ID:      core.NewID("prg"),
			Type:    models.MessageTypeAgentProgress,
			Payload: progress,
		}
		mh.messageSender.QueueProgressMessage("cc_message", progressMsg)
	})

	var claudeResult *services.CLIAgentResult
	if jobData.WorktreePath != "" {
		log.Info("🌳 Continuing Claude session in worktree: %s", jobData.WorktreePath)
	}
	reasoningEffort := effortForTurn(payload.JobID, jobData.ReasoningEffort, jobData.EffortModel, mh.claudeService.Model())
	sessionTimeout := timeoutForTurn(payload.JobID, sessionTimeoutMs)
	toolFolder := mh.folderForFollowUp(jobData, repoContext)
	claudeResult, err = mh.claudeService.ContinueConversationWithProgress(toolContext(turnCtx, jobData.Repos, jobData.WorktreePath), sessionID, finalPrompt, systemPrompt, toolFolder, reasoningEffort, sessionTimeout, progressEmitter)
	if turnCtx.Err() != nil {
		stoppedJob := *jobData
		stoppedJob.SessionTimeoutMs = sessionTimeoutMs
		stoppedJob.LastMessage = payload.Message
		stoppedJob.ProcessedMessageID = payload.ProcessedMessageID
		stoppedJob.MessageLink = payload.MessageLink
		stoppedJob.UnsavedWork = workMayBeUnsaved(jobData.Mode, repoContext)
		stoppedJob.LastTurnAt = time.Now()
		return mh.finishStoppedTurn(stoppedJob, claudeResult, err)
	}
	if err != nil {
		// runTurn posts the returned error to the thread; posting it here too showed it twice.
		log.Info("❌ Error continuing %s session: %v", mh.claudeService.AgentName(), err)

		// Mark job as failed so the processor goroutine can exit and free up a worker slot
		failedJob := models.JobData{
			JobID:              payload.JobID,
			BranchName:         jobData.BranchName,
			WorktreePath:       jobData.WorktreePath,
			SessionInJobFolder: jobData.SessionInJobFolder,
			SessionHasRules:    jobData.SessionHasRules,
			SecureModeTold:     jobData.SecureModeTold,
			OutsideFilesTold:   jobData.OutsideFilesTold,
			ClaudeSessionID:    cmp.Or(sessionLeftByTimeout(err), jobData.ClaudeSessionID),
			PullRequestID:      jobData.PullRequestID,
			ProcessedMessageID: payload.ProcessedMessageID,
			MessageLink:        payload.MessageLink,
			Status:             models.JobStatusFailed,
			Mode:               jobData.Mode,
			ReasoningEffort:    jobData.ReasoningEffort,
			EffortModel:        jobData.EffortModel,
			SessionTimeoutMs:   sessionTimeoutMs,
			UpdatedAt:          time.Now(),
			StartedAt:          jobData.StartedAt,
			PullRequests:       jobData.PullRequests,
			Repos:              jobData.Repos,
			UnsavedWork:        workMayBeUnsaved(jobData.Mode, repoContext),
			LastTurnAt:         time.Now(),
		}
		if updateErr := mh.appState.UpdateJobData(payload.JobID, failedJob); updateErr != nil {
			log.Error("❌ Failed to mark job as failed: %v", updateErr)
		} else {
			log.Info("💾 Marked job %s as failed due to Claude session error", payload.JobID)
		}
		mh.saveUnfinishedWork(failedJob)

		return fmt.Errorf("error continuing %s session: %w", mh.claudeService.AgentName(), err)
	}

	// Upload outbound attachments if the agent produced any files
	var outboundAttachmentIDs []string
	outboundFiles, scanErr := utils.ScanOutboundAttachments(payload.JobID)
	if scanErr != nil {
		log.Warn("Failed to scan outbound attachments for job %s: %v", payload.JobID, scanErr)
	} else if len(outboundFiles) > 0 {
		log.Info("Found %d outbound attachment(s) for job %s, uploading...", len(outboundFiles), payload.JobID)
		uploadedIDs, uploadErr := utils.UploadOutboundAttachments(mh.agentsApiClient, payload.JobID)
		if uploadErr != nil {
			log.Warn("Failed to upload outbound attachments for job %s: %v", payload.JobID, uploadErr)
		} else {
			outboundAttachmentIDs = uploadedIDs
			log.Info("Uploaded %d outbound attachment(s) for job %s: %v", len(outboundAttachmentIDs), payload.JobID, outboundAttachmentIDs)
		}

		if clearErr := utils.ClearOutboundAttachments(payload.JobID); clearErr != nil {
			log.Warn("Failed to clear outbound attachments for job %s: %v", payload.JobID, clearErr)
		}
	}

	// Send assistant response back first
	assistantPayload := models.AssistantMessagePayload{
		JobID:              payload.JobID,
		Message:            claudeResult.Output,
		ProcessedMessageID: payload.ProcessedMessageID,
		AttachmentIDs:      outboundAttachmentIDs,
	}
	applyUsageToAssistantPayload(&assistantPayload, claudeResult.Usage)

	assistantMsg := models.BaseMessage{
		ID:      core.NewID("msg"),
		Type:    models.MessageTypeAssistantMessage,
		Payload: assistantPayload,
	}
	completedJob := models.JobData{
		JobID:              payload.JobID,
		BranchName:         jobData.BranchName,
		WorktreePath:       jobData.WorktreePath, // Preserve worktree path
		SessionInJobFolder: jobData.SessionInJobFolder,
		SessionHasRules:    jobData.SessionHasRules,
		SecureModeTold:     jobData.SecureModeTold,
		OutsideFilesTold:   jobData.OutsideFilesTold,
		Mode:               jobData.Mode,
		ReasoningEffort:    jobData.ReasoningEffort,
		EffortModel:        jobData.EffortModel,
		SessionTimeoutMs:   sessionTimeoutMs,
		ClaudeSessionID:    claudeResult.SessionID,
		PullRequestID:      jobData.PullRequestID,
		ProcessedMessageID: payload.ProcessedMessageID,
		MessageLink:        payload.MessageLink,
		Status:             models.JobStatusCompleted,
		UpdatedAt:          time.Now(),
		StartedAt:          jobData.StartedAt,
		PullRequests:       jobData.PullRequests,
		Repos:              jobData.Repos,
		UnsavedWork:        workMayBeUnsaved(jobData.Mode, repoContext),
		LastTurnAt:         time.Now(),
	}
	if err := mh.finishTurnWithReply(completedJob, assistantMsg); err != nil {
		log.Error("❌ Failed to persist final job state: %v", err)
		return fmt.Errorf("failed to persist final job state: %w", err)
	}
	log.Info("🤖 Queued assistant response (message ID: %s, attachments: %d)", assistantMsg.ID, len(outboundAttachmentIDs))
	log.Info("💾 Persisted final job state with completed status")

	// runTurn acks the message and takes it off the recovery queue. Follow-ups waiting behind
	// this turn stay queued so a restart still runs them.

	// Add delay to ensure git activity message comes after assistant message
	time.Sleep(200 * time.Millisecond)
	mh.saveWorkAndLookUpPR(completedJob, payload.ProcessedMessageID, usecases.SavedWorkCommitMessage)

	log.Info("📋 Completed successfully - handled user message")
	return nil
}

func (mh *MessageHandler) handleCheckIdleJobs(msg models.BaseMessage) error {
	log.Info("📋 Starting to handle check idle jobs message")
	var payload models.CheckIdleJobsPayload
	if err := unmarshalPayload(msg.Payload, &payload); err != nil {
		log.Info("❌ Failed to unmarshal check idle jobs payload: %v", err)
		return fmt.Errorf("failed to unmarshal check idle jobs payload: %w", err)
	}

	log.Info("🔍 Checking all assigned jobs for idleness")

	// Get all job data from app state
	allJobData := mh.appState.GetAllJobs()
	if len(allJobData) == 0 {
		log.Info("📋 No jobs assigned to this agent")
		return nil
	}

	log.Info("🔍 Found %d jobs assigned to this agent", len(allJobData))

	// Check each job for idleness
	for jobID, jobData := range allJobData {
		log.Info("🔍 Checking job %s on branch %s", jobID, jobData.BranchName)

		if err := mh.checkJobIdleness(jobID, jobData); err != nil {
			log.Info("❌ Failed to check idleness for job %s: %v", jobID, err)
			// Continue checking other jobs even if one fails
			continue
		}
	}

	log.Info("📋 Completed successfully - checked all jobs for idleness")
	return nil
}

func (mh *MessageHandler) checkJobIdleness(jobID string, jobData models.JobData) error {
	log.Info("📋 Starting to check idleness for job %s", jobID)

	var prStatus string
	var err error

	if usesJobFolder(&jobData) {
		// Its PRs are in several repos, and nairid does not look them up yet: only inactivity ends it.
		log.Info("ℹ️ Job %s has a job folder - using inactivity timeout only", jobID)
		prStatus = "no_pr"
	} else if jobData.PullRequestID == "none" {
		// We already know this job has no PR - skip API calls entirely
		log.Info("ℹ️ Job %s has no PR (cached) - using inactivity timeout only", jobID)
		prStatus = "no_pr"
	} else if jobData.PullRequestID != "" {
		log.Info("ℹ️ Using stored PR ID %s for job %s", jobData.PullRequestID, jobID)
		prStatus, err = mh.gitUseCase.CheckPRStatusByID(jobData.PullRequestID)
		if err != nil {
			log.Error("❌ Failed to check PR status by ID %s: %v", jobData.PullRequestID, err)
			return fmt.Errorf("failed to check PR status by ID %s: %w", jobData.PullRequestID, err)
		}
	} else {
		log.Info("ℹ️ No stored PR ID for job %s, using branch-based check", jobID)
		prStatus, err = mh.gitUseCase.CheckPRStatus(jobData.BranchName)
		if err != nil {
			log.Error("❌ Failed to check PR status for branch %s: %v", jobData.BranchName, err)
			return fmt.Errorf("failed to check PR status for branch %s: %w", jobData.BranchName, err)
		}

		// Cache the "no PR" result so future idle checks skip API calls entirely
		if prStatus == "no_pr" {
			log.Info("📋 Caching 'no PR' result for job %s to avoid future API calls", jobID)
			jobData.PullRequestID = "none"
			// jobData is a snapshot; writing it back whole could revert a concurrent
			// status change to completed and leak the job's dispatcher worker slot.
			if _, updateErr := mh.appState.SetJobPullRequestID(jobID, "none"); updateErr != nil {
				log.Error("❌ Failed to cache no-PR status for job %s: %v", jobID, updateErr)
				// Non-fatal - continue with the idle check
			}
		}
	}

	var reason string
	var shouldComplete bool

	// First check if job has been inactive for 25 hours (regardless of PR status)
	inactivityThreshold := 25 * time.Hour
	if time.Since(jobData.UpdatedAt) > inactivityThreshold {
		log.Info("⏰ Job %s has been inactive for more than 25 hours - marking as complete", jobID)
		reason = "Job complete - Thread is inactive"
		shouldComplete = true
	} else {
		// Job is still within active window, check PR status
		switch prStatus {
		case "merged":
			reason = "Job complete - Pull request was merged"
			if merger := mh.resolvePRMerger(jobID, jobData); merger != "" {
				reason = fmt.Sprintf("Job complete - Pull request was merged by %s", merger)
			}
			shouldComplete = true
			log.Info("✅ Job %s PR was merged - marking as complete", jobID)
		case "closed":
			reason = "Job complete - Pull request was closed"
			shouldComplete = true
			log.Info("✅ Job %s PR was closed - marking as complete", jobID)
		case "open":
			log.Info("ℹ️ Job %s has open PR - not marking as complete", jobID)
			shouldComplete = false
		case "no_pr":
			log.Info("ℹ️ Job %s has no PR - not marking as complete (still within 25-hour activity window)", jobID)
			shouldComplete = false
		default:
			log.Info("ℹ️ Job %s PR status unclear (%s) - keeping active", jobID, prStatus)
			shouldComplete = false
		}
	}

	if shouldComplete {
		release, claimed := mh.claimCompletion(jobID)
		if !claimed {
			log.Warn("⏳ Job %s is ready to complete (%s) but a turn is running or a message is waiting, retrying at the next check", jobID, reason)
			return nil
		}
		defer release()

		// jobData can be minutes old: a turn may have finished since, or an overlapping check
		// completed the job.
		current, exists := mh.appState.GetJobData(jobID)
		if !exists || !current.UpdatedAt.Equal(jobData.UpdatedAt) {
			log.Info("⏳ Job %s changed during its idle check, retrying at the next check", jobID)
			return nil
		}
		mh.saveBeforeJobEnds(*current)

		if err := mh.sendJobCompleteMessage(jobID, reason); err != nil {
			log.Error("❌ Failed to send job complete message for job %s: %v", jobID, err)
			return fmt.Errorf("failed to send job complete message: %w", err)
		}

		// Remove job and its queued messages from app state since it's complete
		if err := mh.appState.RemoveQueuedMessagesForJob(jobID); err != nil {
			log.Warn("⚠️ Failed to clean up queued messages for completed job %s: %v", jobID, err)
		}
		if err := mh.appState.RemoveJob(jobID); err != nil {
			log.Error("❌ Failed to remove job from app state: %v", err)
			return fmt.Errorf("failed to remove job from app state: %w", err)
		}
		log.Info("🗑️ Removed completed job %s from app state", jobID)

		// Evict the job from the dispatcher to close its message channel.
		// Without this, processJobMessages() stays blocked on `for msg := range ch`
		// holding a worker pool slot even though the job is done, preventing new jobs
		// from being processed (zombie worker bug).
		if mh.jobEvictor != nil {
			mh.jobEvictor.EvictJob(jobID)
		}
	}

	log.Info("📋 Completed successfully - checked idleness for job %s", jobID)
	return nil
}

func (mh *MessageHandler) claimCompletion(jobID string) (release func(), claimed bool) {
	if mh.turns.IsRunning(jobID) {
		return nil, false
	}
	if mh.jobEvictor == nil {
		return func() {}, true
	}
	if !mh.jobEvictor.ClaimCompletion(jobID) {
		return nil, false
	}
	return func() { mh.jobEvictor.ReleaseCompletion(jobID) }, true
}

// resolvePRMerger returns the display name of the user who merged the job's PR,
// using the stored PR ID when available and falling back to the branch name.
// Returns an empty string (and logs a warning) on any lookup failure so the
// caller can fall back to the plain "Pull request was merged" message.
func (mh *MessageHandler) resolvePRMerger(jobID string, jobData models.JobData) string {
	var merger string
	var err error

	if jobData.PullRequestID != "" && jobData.PullRequestID != "none" {
		merger, err = mh.gitUseCase.GetPRMergedByID(jobData.PullRequestID)
	} else {
		merger, err = mh.gitUseCase.GetPRMergedBy(jobData.BranchName)
	}

	if err != nil {
		log.Warn("⚠️ Failed to resolve PR merger for job %s: %v", jobID, err)
		return ""
	}

	return merger
}

func (mh *MessageHandler) sendJobCompleteMessage(jobID, reason string) error {
	log.Info("📋 Sending job complete message for job %s with reason: %s", jobID, reason)

	payload := models.JobCompletePayload{
		JobID:  jobID,
		Reason: reason,
	}

	jobMsg := models.BaseMessage{
		ID:      core.NewID("msg"),
		Type:    models.MessageTypeJobComplete,
		Payload: payload,
	}
	mh.messageSender.QueueMessage("cc_message", jobMsg)
	log.Info("📤 Queued job complete message for job: %s (message ID: %s)", jobID, jobMsg.ID)

	return nil
}

func (mh *MessageHandler) sendSystemMessage(message, slackMessageID, jobID string) error {
	payload := models.SystemMessagePayload{
		Message:            message,
		ProcessedMessageID: slackMessageID,
		JobID:              jobID,
	}

	sysMsg := models.BaseMessage{
		ID:      core.NewID("msg"),
		Type:    models.MessageTypeSystemMessage,
		Payload: payload,
	}
	mh.messageSender.QueueMessage("cc_message", sysMsg)
	log.Info("⚙️ Queued system message: %s (message ID: %s)", message, sysMsg.ID)

	return nil
}

// sendErrorMessage sends an error as a system message. The Claude service handles
// all error processing internally, so we just need to format and send the error.
func (mh *MessageHandler) sendErrorMessage(err error, slackMessageID, jobID string) error {
	return mh.sendSystemMessage(errorMessageText(err), slackMessageID, jobID)
}

// errorMessageText keeps the "nairid encountered error: " prefix: the backend's Slack and
// Discord helpers match on it.
func errorMessageText(err error) string {
	if timeoutErr, ok := core.IsSessionTimeout(err); ok {
		return "nairid encountered error: " + timeoutErr.UserMessage()
	}
	return fmt.Sprintf("nairid encountered error: %v", clients.RedactURLCredentials(err.Error()))
}

func (mh *MessageHandler) sendProcessingMessage(processedMessageID, jobID string) error {
	processingMessageMsg := models.BaseMessage{
		ID:   core.NewID("msg"),
		Type: models.MessageTypeProcessingMessage,
		Payload: models.ProcessingMessagePayload{
			ProcessedMessageID: processedMessageID,
			JobID:              jobID,
		},
	}

	mh.messageSender.QueueMessage("cc_message", processingMessageMsg)
	log.Info("🔔 Queued processing message notification for message: %s", processedMessageID)
	return nil
}

func extractPRNumber(prURL string) string {
	if prURL == "" {
		return ""
	}

	// Extract PR number from URL like https://github.com/user/repo/pull/1234
	parts := strings.Split(prURL, "/")
	if len(parts) > 0 && parts[len(parts)-1] != "" {
		return "#" + parts[len(parts)-1]
	}

	return ""
}

// stripAccessTokenFromURL removes x-access-token authentication from URLs
// Converts: https://x-access-token:TOKEN@github.com/owner/repo
// To: https://github.com/owner/repo
func stripAccessTokenFromURL(url string) string {
	if url == "" {
		return ""
	}

	// Check if URL contains x-access-token
	if strings.Contains(url, "x-access-token") && strings.Contains(url, "@") {
		// Split by @ to separate credentials from host
		parts := strings.Split(url, "@")
		if len(parts) >= 2 {
			// Take everything after the last @ symbol (handles multiple @ symbols)
			hostAndPath := parts[len(parts)-1]
			// Reconstruct URL with https://
			return "https://" + hostAndPath
		}
	}

	return url
}

func pullRequestOpenedText(pullRequestURL string) string {
	return fmt.Sprintf("Agent opened a [pull request](%s)", pullRequestURL)
}

func (mh *MessageHandler) sendGitActivitySystemMessage(
	commitResult *usecases.AutoCommitResult,
	slackMessageID string,
	jobID string,
) error {
	if commitResult == nil {
		return nil
	}

	if commitResult.JustCreatedPR && commitResult.PullRequestLink != "" {
		// New PR created
		message := pullRequestOpenedText(commitResult.PullRequestLink)
		if err := mh.sendSystemMessage(message, slackMessageID, jobID); err != nil {
			log.Info("❌ Failed to send PR creation system message: %v", err)
			return fmt.Errorf("failed to send PR creation system message: %w", err)
		}
	} else if !commitResult.JustCreatedPR && commitResult.CommitHash != "" && commitResult.RepositoryURL != "" {
		// Commit added to existing PR
		shortHash := commitResult.CommitHash
		if len(shortHash) > 7 {
			shortHash = shortHash[:7]
		}
		// Strip access token from repository URL before sending
		cleanRepoURL := stripAccessTokenFromURL(commitResult.RepositoryURL)
		commitURL := fmt.Sprintf("%s/commit/%s", cleanRepoURL, commitResult.CommitHash)
		message := fmt.Sprintf("New commit added: [%s](%s)", shortHash, commitURL)

		// Add PR link if available
		if commitResult.PullRequestLink != "" {
			prNumber := extractPRNumber(commitResult.PullRequestLink)
			if prNumber != "" {
				message += fmt.Sprintf(" in [%s](%s)", prNumber, commitResult.PullRequestLink)
			}
		}

		if err := mh.sendSystemMessage(message, slackMessageID, jobID); err != nil {
			log.Info("❌ Failed to send commit system message: %v", err)
			return fmt.Errorf("failed to send commit system message: %w", err)
		}
	}

	return nil
}

// prependSenderMetadata prepends a sender identification header to the message
// if user metadata is available. Returns the original message unchanged if no metadata.
func prependSenderMetadata(message string, metadata *models.UserMetadata) string {
	label := models.FormatSenderLabel(metadata)
	if label == "" {
		return message
	}
	return fmt.Sprintf("[Sender: %s]\n\n%s", label, message)
}

func unmarshalPayload(payload any, target any) error {
	if payload == nil {
		return nil
	}

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	return json.Unmarshal(payloadBytes, target)
}

// PersistQueuedMessage extracts payload from message and persists it to queue for crash recovery
func (mh *MessageHandler) PersistQueuedMessage(msg models.BaseMessage) error {
	rawPayload, err := json.Marshal(msg.Payload)
	if err != nil {
		return fmt.Errorf("failed to marshal %s payload: %w", msg.Type, err)
	}
	if msg.Type == models.MessageTypeStartConversation {
		var payload models.StartConversationPayload
		if err := unmarshalPayload(msg.Payload, &payload); err != nil {
			return fmt.Errorf("failed to unmarshal StartConversation payload: %w", err)
		}
		mh.noteMessageSeen(payload.ProcessedMessageID)

		queuedMsg := models.QueuedMessage{
			ProcessedMessageID: payload.ProcessedMessageID,
			JobID:              payload.JobID,
			MessageType:        msg.Type,
			Message:            payload.Message,
			MessageLink:        payload.MessageLink,
			QueuedAt:           time.Now(),
			Payload:            rawPayload,
		}
		if err := mh.appState.AddQueuedMessage(queuedMsg); err != nil {
			return fmt.Errorf("failed to persist queued message %s: %w", payload.ProcessedMessageID, err)
		}

		log.Info("💾 Persisted queued message: %s", payload.ProcessedMessageID)
		return nil
	}

	if msg.Type == models.MessageTypeUserMessage {
		var payload models.UserMessagePayload
		if err := unmarshalPayload(msg.Payload, &payload); err != nil {
			return fmt.Errorf("failed to unmarshal UserMessage payload: %w", err)
		}

		queuedMsg := models.QueuedMessage{
			ProcessedMessageID: payload.ProcessedMessageID,
			JobID:              payload.JobID,
			MessageType:        msg.Type,
			Message:            payload.Message,
			MessageLink:        payload.MessageLink,
			QueuedAt:           time.Now(),
			Payload:            rawPayload,
		}
		if err := mh.appState.AddQueuedMessage(queuedMsg); err != nil {
			return fmt.Errorf("failed to persist queued message %s: %w", payload.ProcessedMessageID, err)
		}

		log.Info("💾 Persisted queued message: %s", payload.ProcessedMessageID)
		return nil
	}

	return fmt.Errorf("unsupported message type: %s", msg.Type)
}
