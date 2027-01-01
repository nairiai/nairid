package models

import (
	"regexp"
	"strings"
)

// AgentMode represents the mode of a conversation
type AgentMode string

const (
	AgentModeExecute AgentMode = "execute"
	AgentModeAsk     AgentMode = "ask"
)

// Platform represents the source platform of a message
type Platform string

const (
	PlatformSlack   Platform = "slack"
	PlatformDiscord Platform = "discord"
	PlatformWeb     Platform = "web"
)

// UserMetadata represents optional user information from incoming messages
type UserMetadata struct {
	ID       *string   `json:"id,omitempty"`
	Name     *string   `json:"name,omitempty"`
	Email    *string   `json:"email,omitempty"`
	Platform *Platform `json:"platform,omitempty"`
}

// slackEmailRegex matches Slack's mrkdwn email format: <mailto:email@example.com|email@example.com>
var slackEmailRegex = regexp.MustCompile(`<mailto:[^|]+\|([^>]+)>`)

// CleanEmail extracts a plain email address from Slack's mrkdwn format.
// Input like "<mailto:user@example.com|user@example.com>" returns "user@example.com".
// Plain email addresses are returned as-is.
func CleanEmail(email string) string {
	if m := slackEmailRegex.FindStringSubmatch(email); len(m) == 2 {
		return m[1]
	}
	return email
}

// FormatSenderLabel returns a formatted string identifying the sender,
// or empty string if no metadata is available.
// Example output: "Pres (pmihaylov95@gmail.com) via slack"
func FormatSenderLabel(metadata *UserMetadata) string {
	if metadata == nil {
		return ""
	}

	var parts []string
	if metadata.Name != nil && *metadata.Name != "" {
		parts = append(parts, *metadata.Name)
	}
	if metadata.Email != nil && *metadata.Email != "" {
		email := CleanEmail(*metadata.Email)
		parts = append(parts, "("+email+")")
	}
	if metadata.Platform != nil {
		parts = append(parts, "via "+string(*metadata.Platform))
	}

	if len(parts) == 0 {
		return ""
	}

	return strings.Join(parts, " ")
}

// Message types
const (
	MessageTypeStartConversation = "start_conversation_v1"
	MessageTypeUserMessage       = "user_message_v1"
	MessageTypeAssistantMessage  = "assistant_message_v1"
	MessageTypeSystemMessage     = "system_message_v1"
	MessageTypeProcessingMessage = "processing_message_v1"
	MessageTypeCheckIdleJobs     = "check_idle_jobs_v1"
	MessageTypeJobComplete       = "job_complete_v1"
	MessageTypeAgentProgress     = "agent_progress_v1"
	MessageTypeStopTurn          = "stop_turn_v1"
	MessageTypeTurnStopped       = "turn_stopped_v1"
	MessageTypeMessageSteered    = "message_steered_v1"
	MessageTypeRefreshConfig     = "refresh_config_v1"
	MessageTypeUploadFiles       = "upload_files_v1"
	MessageTypeDownloadFiles     = "download_files_v1"
)

type BaseMessage struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Payload any    `json:"payload,omitempty"`
}

// MessageAttachment represents an attachment in a message
type MessageAttachment struct {
	AttachmentID string `json:"attachment_id"` // ID of attachment stored in database
}

// PreviousMessage represents a message from the thread history
type PreviousMessage struct {
	Message string `json:"message"`
	// Sender says who wrote it, in a turn with the Slack tools.
	Sender      string              `json:"sender,omitempty"`
	Attachments []MessageAttachment `json:"attachments,omitempty"`
}

type StartConversationPayload struct {
	JobID              string              `json:"job_id"`
	Message            string              `json:"message"`
	ProcessedMessageID string              `json:"processed_message_id"`
	MessageLink        string              `json:"message_link"`
	Mode               AgentMode           `json:"mode"`
	SystemPrompt       string              `json:"system_prompt"`
	Attachments        []MessageAttachment `json:"attachments,omitempty"`
	PreviousMessages   []PreviousMessage   `json:"previous_messages,omitempty"`
	SenderMetadata     *UserMetadata       `json:"sender_metadata,omitempty"`
	// ReasoningEffort is one of low/medium/high/xhigh/max/ultra, or empty for the model default.
	// ReasoningEffortModel is the --model id the backend checked the level against; the
	// level is only applied when it matches this container's model.
	ReasoningEffort      string `json:"reasoning_effort,omitempty"`
	ReasoningEffortModel string `json:"reasoning_effort_model,omitempty"`
	// SessionTimeoutMs is the agent's own cap on one CLI run; 0 means use NAIRI_MAX_SESSION_MS or 1h.
	SessionTimeoutMs int64 `json:"session_timeout_ms,omitempty"`
	// AcceptsSteering: messages sent while this turn runs may join it.
	AcceptsSteering bool `json:"accepts_steering,omitempty"`
	// SlackTools: this turn talks to people with the Slack MCP server.
	SlackTools *SlackToolsOffer `json:"slack_tools,omitempty"`
}

// SlackToolsOffer is what the backend sends for a turn that may use the Slack MCP server. In its text
// SlackToolsServerPlaceholder stands for the server's name.
type SlackToolsOffer struct {
	ServerName   string `json:"server_name"`
	Instructions string `json:"instructions"`
}

const SlackToolsServerPlaceholder = "{{server}}"

// SlackTurnCheckPayload asks the backend whether a turn with the Slack tools may end.
type SlackTurnCheckPayload struct {
	JobID              string   `json:"job_id"`
	ProcessedMessageID string   `json:"processed_message_id"`
	SteeredMessageIDs  []string `json:"steered_message_ids,omitempty"`
	// SteeredMsAgo is how long ago the agent read each of SteeredMessageIDs. An age, as clocks can differ.
	SteeredMsAgo []int64 `json:"steered_ms_ago,omitempty"`
	// NewestFileMsAgo is how long ago the agent saved the last file it sends with the turn, if there is any.
	NewestFileMsAgo *int64 `json:"newest_file_ms_ago,omitempty"`
}

// MessageDeliverySteer asks for a message to join the running turn instead of waiting for its own.
const MessageDeliverySteer = "steer"

type UserMessagePayload struct {
	JobID              string              `json:"job_id"`
	Message            string              `json:"message"`
	ProcessedMessageID string              `json:"processed_message_id"`
	MessageLink        string              `json:"message_link"`
	Attachments        []MessageAttachment `json:"attachments,omitempty"`
	PreviousMessages   []PreviousMessage   `json:"previous_messages,omitempty"`
	SenderMetadata     *UserMetadata       `json:"sender_metadata,omitempty"`
	// SessionTimeoutMs, when > 0, replaces the job's stored value from this turn on.
	SessionTimeoutMs int64 `json:"session_timeout_ms,omitempty"`
	// Delivery is MessageDeliverySteer, or empty when the message waits.
	Delivery string `json:"delivery,omitempty"`
	// AcceptsSteering: messages sent while this message's own turn runs may join it.
	AcceptsSteering bool `json:"accepts_steering,omitempty"`
	// SlackTools: this turn talks to people with the Slack MCP server.
	SlackTools *SlackToolsOffer `json:"slack_tools,omitempty"`
}

type AssistantMessagePayload struct {
	JobID              string   `json:"job_id"`
	Message            string   `json:"message"`
	ProcessedMessageID string   `json:"processed_message_id"`
	AttachmentIDs      []string `json:"attachment_ids,omitempty"`
	// SteeredMessageIDs joined this turn and are answered by this reply.
	SteeredMessageIDs []string `json:"steered_message_ids,omitempty"`
	// Optional cost and token usage reported by the harness.
	// Claude/Codex/OpenCode populate what they know after the turn completes.
	CostUSD          *float64 `json:"cost_usd,omitempty"`
	InputTokens      *int64   `json:"input_tokens,omitempty"`
	OutputTokens     *int64   `json:"output_tokens,omitempty"`
	CacheReadTokens  *int64   `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int64   `json:"cache_write_tokens,omitempty"`
	Model            *string  `json:"model,omitempty"`
	// SlackTools: the turn had the Slack tools, so Message is not posted and FileNotes is.
	SlackTools bool `json:"slack_tools,omitempty"`
	// SlackTurnUnchecked: such a turn ended before the agent could be reminded to answer. The backend then posts
	// Message if the agent said nothing with the tools.
	SlackTurnUnchecked bool   `json:"slack_turn_unchecked,omitempty"`
	FileNotes          string `json:"file_notes,omitempty"`
}

// AddFileNotes tells people which files the reply does not have.
func (p *AssistantMessagePayload) AddFileNotes(notes string) {
	if p.SlackTools {
		p.FileNotes += notes
		return
	}
	p.Message += notes
}

type SystemMessagePayload struct {
	Message            string `json:"message"`
	ProcessedMessageID string `json:"processed_message_id"`
	JobID              string `json:"job_id"`
	// SteeredMessageIDs joined the turn this message ends.
	SteeredMessageIDs []string `json:"steered_message_ids,omitempty"`
}

// MessageSteeredPayload says the agent has read a message into the turn of IntoMessageID.
type MessageSteeredPayload struct {
	JobID              string `json:"job_id"`
	ProcessedMessageID string `json:"processed_message_id"`
	IntoMessageID      string `json:"into_message_id"`
	SlackTools         bool   `json:"slack_tools,omitempty"`
}

type ProcessingMessagePayload struct {
	ProcessedMessageID string `json:"processed_message_id"`
	JobID              string `json:"job_id"`
	SlackTools         bool   `json:"slack_tools,omitempty"`
}

type CheckIdleJobsPayload struct {
	// Empty payload - agent checks all its jobs
}

type JobCompletePayload struct {
	JobID  string `json:"job_id"`
	Reason string `json:"reason"`
}

// RequestedAt identifies the request, so its second delivery (socket, then poll) is ignored.
type StopTurnPayload struct {
	JobID       string `json:"job_id"`
	RequestedBy string `json:"requested_by,omitempty"`
	RequestedAt string `json:"requested_at,omitempty"`
	// Released: the backend gave the job to another agent, so this one forgets it after the stop.
	Released bool `json:"released,omitempty"`
}

// UploadFilesPayload is the backend asking for files of a job in the middle of its turn, to post them in Slack at
// once. Files are names in the job's attachments folder, or full paths of files there.
type UploadFilesPayload struct {
	RequestID string   `json:"request_id"`
	JobID     string   `json:"job_id"`
	Files     []string `json:"files"`
	MaxBytes  int64    `json:"max_bytes"`  // for all files together
	TimeoutMs int64    `json:"timeout_ms"` // uploads stop then
}

// DownloadFilesPayload is the backend giving a job files in the middle of its turn. They go where the files of its
// messages are. The answer is an UploadedFile for each, with the path as its file.
type DownloadFilesPayload struct {
	RequestID     string   `json:"request_id"`
	JobID         string   `json:"job_id"`
	AttachmentIDs []string `json:"attachment_ids"`
}

// UploadedFile answers for one of the files: its attachment, or why there is none, in words for the agent.
type UploadedFile struct {
	File         string `json:"file"`
	AttachmentID string `json:"attachment_id,omitempty"`
	Error        string `json:"error,omitempty"`
}

const (
	TurnStopOutcomeStopped    = "stopped"
	TurnStopOutcomeNotRunning = "not_running"
)

// TurnStoppedPayload is nairid's answer to a stop request. SessionID is the CLI
// session the conversation can be resumed with, when one is known.
type TurnStoppedPayload struct {
	JobID              string `json:"job_id"`
	ProcessedMessageID string `json:"processed_message_id,omitempty"`
	Outcome            string `json:"outcome"`
	SessionID          string `json:"session_id,omitempty"`
	// SteeredMessageIDs joined the turn, and ended with it.
	SteeredMessageIDs []string `json:"steered_message_ids,omitempty"`
}

// AgentProgressType identifies the kind of progress event
type AgentProgressType string

const (
	ProgressTypeToolUse       AgentProgressType = "tool_use"
	ProgressTypeText          AgentProgressType = "text"
	ProgressTypeStep          AgentProgressType = "step"
	ProgressTypeToolHeartbeat AgentProgressType = "tool_heartbeat"
	ProgressTypeSubagent      AgentProgressType = "subagent"
)

// AgentProgressPayload is a uniform format for agent progress events from all CLI agents
type AgentProgressPayload struct {
	JobID              string            `json:"job_id"`
	ProcessedMessageID string            `json:"processed_message_id"`
	ProgressType       AgentProgressType `json:"progress_type"`
	ToolName           string            `json:"tool_name,omitempty"`
	ToolInput          string            `json:"tool_input,omitempty"`
	ToolDescription    string            `json:"tool_description,omitempty"`
	ToolStatus         string            `json:"tool_status,omitempty"`
	ToolUseID          string            `json:"tool_use_id,omitempty"`
	ToolOutput         string            `json:"tool_output,omitempty"`
	TextDelta          string            `json:"text_delta,omitempty"`
	Summary            string            `json:"summary,omitempty"`
	ParentToolUseID    string            `json:"parent_tool_use_id,omitempty"`
	SlackTools         bool              `json:"slack_tools,omitempty"`
}
