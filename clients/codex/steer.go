package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"nairid/clients"
	"nairid/clients/agentcmd"
	"nairid/core/log"
)

// minCodexForSteering is the oldest Codex tested to take messages through its app server while it works.
var minCodexForSteering = [3]int{0, 166, 0}

// serverExitGrace is how long the app server may take to exit once its turn is over.
var serverExitGrace = 10 * time.Second

var (
	steeringOnce   sync.Once
	steeringCached bool
)

func codexTakesSteering(ctx context.Context) bool {
	steeringOnce.Do(func() {
		steeringCached = clients.CLIVersionAtLeast(ctx, "Codex", runCodexVersion, clients.CodexVersionLine, minCodexForSteering)
		if !steeringCached {
			log.Info("Codex is older than 0.166.0 or its version is unknown; messages sent during a turn wait for it to end")
		}
	})
	return steeringCached
}

// runSteerable runs one turn on a Codex app server of its own, which ends with the turn. ran is false when
// messages can't join this turn or the server never took the prompt, so `codex exec` can still run it.
func (c *CodexClient) runSteerable(
	ctx context.Context, threadID, prompt string, options *clients.CodexOptions, onLine clients.ProgressCallback,
) (output string, ran bool, err error) {
	steering := clients.SteeringFrom(ctx)
	if steering == nil || !codexTakesSteering(ctx) {
		return "", false, nil
	}
	folder, err := filepath.Abs(c.folder(options))
	if err != nil {
		log.Warn("⚠️ Could not resolve the Codex folder, so messages wait for this turn: %v", err)
		return "", false, nil
	}

	timeout := options.RunTimeout()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	serverCtx, stopServer := context.WithCancel(ctx)
	defer stopServer()

	args := c.buildServerArgs(ctx, options)
	log.Info("Codex command: %s", clients.ArgsForLog(args, prompt))
	cmd := clients.BuildAgentCommandWithContextAndWorkDir(serverCtx, c.folder(options), "codex", args...)
	turn := newServerTurn(steering, threadID, prompt, folder, options, onLine)
	turn.sandbox = c.sandboxMode(options)
	turn.onEnd = func() { time.AfterFunc(serverExitGrace, stopServer) }

	log.Info("Running Codex app server (timeout: %s)", timeout)
	said, err := turn.run(cmd)
	if turn.finished && turn.problem == "" {
		// The answer is whole, so nothing that ends the server after it matters: not a shutdown, a stop or the timeout.
		// Reported as an error, the finished prompt would run again.
		err = nil
	}
	if turn.finished && err != nil && ctx.Err() == nil && !errors.Is(err, clients.ErrStoppedForShutdown) {
		err = nil // failure() below says what went wrong with the turn
	}
	if err == nil {
		err = turn.failure()
	}
	if err == nil {
		log.Info("📋 Completed successfully - Codex app server finished its turn")
		return strings.TrimSpace(turn.output.String()), true, nil
	}
	if !turn.prompted && ctx.Err() == nil && !errors.Is(err, clients.ErrStoppedForShutdown) {
		log.Warn("⚠️ Codex app server did not take the prompt, using codex exec: %v", err)
		return "", false, nil
	}
	return "", true, agentcmd.WrapError(ctx, &clients.CommandError{Err: err, Output: turn.output.String() + diagnostics(said)}, "Codex", timeout)
}

// buildServerArgs gives the app server the settings buildBaseArgs gives `codex exec`, which are config keys here.
func (c *CodexClient) buildServerArgs(ctx context.Context, options *clients.CodexOptions) []string {
	if options == nil {
		options = &clients.CodexOptions{}
	}
	var args []string
	set := func(key, value string) { args = append(args, "-c", key+"="+value) }
	if options.Model != "" {
		set("model", options.Model)
	}
	if options.Effort != "" {
		set("model_reasoning_effort", options.Effort)
	}
	args = append(args, sharedOverrides()...)
	args = append(args, clients.CodexSlackMCPArgs(ctx)...)
	set("approval_policy", "never")
	set("sandbox_mode", c.sandboxMode(options))
	dirs := clients.ExtraDirs(options.OutboundDir)
	if c.permissionMode != "bypassPermissions" && len(dirs) > 0 && codexTakesOutboundDir(ctx) {
		roots, _ := json.Marshal(dirs)
		set("sandbox_workspace_write.writable_roots", string(roots))
	}
	return append(args, "--search", "app-server")
}

// diagnostics are the lines of the server's output that are not messages, which explain a crash.
func diagnostics(output string) string {
	var lines strings.Builder
	for line := range strings.Lines(output) {
		if !json.Valid([]byte(line)) {
			lines.WriteString(line)
		}
	}
	return lines.String()
}

func (c *CodexClient) sandboxMode(options *clients.CodexOptions) string {
	if c.permissionMode == "bypassPermissions" {
		return "danger-full-access"
	}
	if options != nil && options.Sandbox != "" {
		return options.Sandbox
	}
	return "workspace-write"
}

const (
	requestInitialize = iota + 1
	requestThread
	requestTurn
	firstSteerRequest
)

// serverTurn speaks to an app server for one turn, and retells it in the lines `codex exec --json` prints.
type serverTurn struct {
	steering *clients.Steering
	prompt   string
	folder   string
	model    string
	effort   string
	sandbox  string
	onLine   clients.ProgressCallback
	onEnd    func()

	outbox chan []byte
	ended  chan struct{}

	// Used only by the goroutine that reads the server's output.
	threadID string
	turnID   string
	prompted bool // the server may have acted on the prompt
	finished bool // the turn is over, well or not
	problem  string
	usage    tokenTotals
	before   tokenTotals // what the thread had used before this turn
	output   strings.Builder

	mu       sync.Mutex
	requests int
}

type tokenTotals struct {
	Input  int64 `json:"inputTokens"`
	Cached int64 `json:"cachedInputTokens"`
	Output int64 `json:"outputTokens"`
}

func newServerTurn(
	steering *clients.Steering, threadID, prompt, folder string, options *clients.CodexOptions, onLine clients.ProgressCallback,
) *serverTurn {
	turn := &serverTurn{
		steering: steering, threadID: threadID, prompt: prompt, folder: folder, onLine: onLine,
		outbox: make(chan []byte, 64), ended: make(chan struct{}), requests: firstSteerRequest,
	}
	if options != nil {
		turn.model, turn.effort = options.Model, options.Effort
	}
	return turn
}

// run returns all the server printed, however it ended.
func (t *serverTurn) run(cmd *exec.Cmd) (string, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", fmt.Errorf("failed to create stdin pipe: %w", err)
	}
	start := func() {
		// Its own goroutine, so a server that is slow to read never holds up the reading of its output.
		go func() {
			defer func() { _ = stdin.Close() }()
			for {
				select {
				case <-t.ended:
					return
				case line := <-t.outbox:
					if _, err := stdin.Write(line); err != nil {
						return
					}
				}
			}
		}()
		t.request(requestInitialize, "initialize", map[string]any{
			"clientInfo":   map[string]any{"name": "nairid", "version": "1"},
			"capabilities": map[string]any{"experimentalApi": false, "requestAttestation": false, "optOutNotificationMethods": unusedNotifications},
		})
	}
	defer t.end()
	said, err := clients.RunCommandStreamingFrom(cmd, start, t.read)
	var commandErr *clients.CommandError
	if errors.As(err, &commandErr) {
		said = commandErr.Output
	}
	return said, err
}

// unusedNotifications are the ones sent for every piece of text, which would only fill memory.
var unusedNotifications = []string{
	"item/agentMessage/delta", "item/commandExecution/outputDelta", "item/fileChange/outputDelta", "item/plan/delta",
	"item/reasoning/summaryTextDelta", "item/reasoning/textDelta",
}

func (t *serverTurn) end() {
	t.steering.Close()
	select {
	case <-t.ended:
	default:
		close(t.ended)
	}
}

func (t *serverTurn) send(message map[string]any) error {
	line, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("failed to encode the message: %w", err)
	}
	select {
	case <-t.ended:
		return clients.ErrSteeringClosed
	case t.outbox <- append(line, '\n'):
		return nil
	}
}

func (t *serverTurn) request(id int, method string, params map[string]any) {
	if err := t.send(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		log.Warn("⚠️ Could not send %s to the Codex app server: %v", method, err)
	}
}

func textInput(text string) []map[string]any {
	return []map[string]any{{"type": "text", "text": text, "text_elements": []any{}}}
}

func (t *serverTurn) deliver(threadID, turnID string) func(id, prompt string) error {
	return func(id, prompt string) error {
		t.mu.Lock()
		t.requests++
		request := t.requests
		t.mu.Unlock()
		return t.send(map[string]any{"id": request, "method": "turn/steer", "params": map[string]any{
			"threadId": threadID, "expectedTurnId": turnID, "clientUserMessageId": id, "input": textInput(prompt),
		}})
	}
}

type serverMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *serverError    `json:"error"`
}

type serverError struct {
	Message string `json:"message"`
}

func (t *serverTurn) read(line []byte) {
	var message serverMessage
	if err := json.Unmarshal(line, &message); err != nil {
		return
	}
	hasID := len(message.ID) > 0 && string(message.ID) != "null"
	if hasID && message.Method != "" {
		t.refuse(message)
		return
	}
	if hasID {
		t.readResponse(message)
		return
	}
	t.readNotification(message)
}

// refuse answers what the server asks of its user: there is nobody to ask, and unanswered it would wait forever.
func (t *serverTurn) refuse(message serverMessage) {
	log.Info("Codex app server asked for %s, which is refused", message.Method)
	answer := map[string]any{"id": message.ID, "error": map[string]any{"code": -32601, "message": "not available: no user is present"}}
	if message.Method == "mcpServer/elicitation/request" {
		answer = map[string]any{"id": message.ID, "result": map[string]any{"action": "cancel", "content": nil, "_meta": nil}}
	}
	if err := t.send(answer); err != nil {
		log.Warn("⚠️ Could not answer the Codex app server: %v", err)
	}
}

func (t *serverTurn) readResponse(message serverMessage) {
	var id int
	if err := json.Unmarshal(message.ID, &id); err != nil {
		return
	}
	if message.Error != nil && id > requestTurn {
		log.Info("Codex did not take a message into its turn, so it waits: %s", message.Error.Message)
		return
	}
	if message.Error != nil {
		t.prompted = false
		t.problem = message.Error.Message
		t.end()
		t.onEnd()
		return
	}
	switch id {
	case requestInitialize:
		if err := t.send(map[string]any{"method": "initialized"}); err != nil {
			return
		}
		// Named here too: a resumed thread otherwise keeps the permissions it was saved with, whatever the config says.
		params := map[string]any{"cwd": t.folder, "approvalPolicy": "never", "sandbox": t.sandbox}
		if t.threadID == "" {
			t.request(requestThread, "thread/start", params)
			return
		}
		params["threadId"], params["excludeTurns"] = t.threadID, true
		t.request(requestThread, "thread/resume", params)
	case requestThread:
		var result struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		_ = json.Unmarshal(message.Result, &result)
		t.threadID = result.Thread.ID
		params := map[string]any{"threadId": t.threadID, "input": textInput(t.prompt)}
		if t.model != "" {
			params["model"] = t.model
		}
		if t.effort != "" {
			params["effort"] = t.effort
		}
		t.prompted = true
		t.request(requestTurn, "turn/start", params)
	}
}

type serverEvent struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
	Turn     struct {
		ID     string       `json:"id"`
		Status string       `json:"status"`
		Error  *serverError `json:"error"`
	} `json:"turn"`
	Item       json.RawMessage `json:"item"`
	Error      *serverError    `json:"error"`
	WillRetry  bool            `json:"willRetry"`
	TokenUsage struct {
		Total tokenTotals `json:"total"`
	} `json:"tokenUsage"`
	Plan []struct {
		Step   string `json:"step"`
		Status string `json:"status"`
	} `json:"plan"`
}

func (t *serverTurn) readNotification(message serverMessage) {
	switch message.Method {
	case "turn/started", "turn/completed", "item/started", "item/completed", "turn/plan/updated", "thread/tokenUsage/updated", "error":
	default:
		return
	}
	var event serverEvent
	if err := json.Unmarshal(message.Params, &event); err != nil {
		log.Warn("⚠️ Could not read %s from the Codex app server: %v", message.Method, err)
		return
	}
	// Subagents have threads of their own, whose turns end before this one.
	if event.ThreadID != t.threadID || t.finished {
		return
	}
	if message.Method == "thread/tokenUsage/updated" {
		t.readUsage(event)
		return
	}
	if message.Method == "turn/started" && t.prompted && t.turnID == "" {
		t.turnID = event.Turn.ID
		t.emit(map[string]any{"type": "thread.started", "thread_id": t.threadID})
		t.emit(map[string]any{"type": "turn.started"})
		t.steering.Open(t.deliver(t.threadID, t.turnID))
		return
	}
	if t.turnID == "" {
		return
	}
	switch message.Method {
	case "turn/completed":
		if event.Turn.ID == t.turnID {
			t.complete(event)
		}
	case "item/started":
		t.readItem("item.started", event.Item)
	case "item/completed":
		t.readItem("item.completed", event.Item)
	case "turn/plan/updated":
		steps := make([]map[string]any, 0, len(event.Plan))
		for _, step := range event.Plan {
			steps = append(steps, map[string]any{"text": step.Step, "completed": step.Status == "completed"})
		}
		t.emit(map[string]any{"type": "item.updated", "item": map[string]any{"type": "todo_list", "items": steps}})
	case "error":
		if event.Error != nil {
			t.emit(map[string]any{"type": "error", "message": event.Error.Message})
		}
	}
}

func (t *serverTurn) readUsage(event serverEvent) {
	if t.turnID == "" || event.TurnID != t.turnID {
		t.before = event.TokenUsage.Total
		return
	}
	t.usage = event.TokenUsage.Total
}

func (t *serverTurn) complete(event serverEvent) {
	t.finished = true
	defer t.onEnd()
	defer t.end()
	if event.Turn.Status != "completed" {
		t.problem = "the turn ended as " + event.Turn.Status
		if event.Turn.Error != nil && event.Turn.Error.Message != "" {
			t.problem = event.Turn.Error.Message
		}
		t.emit(map[string]any{"type": "turn.failed", "error": map[string]any{"message": t.problem}})
		return
	}
	used := tokenTotals{}
	if t.usage != (tokenTotals{}) {
		used = tokenTotals{Input: t.usage.Input - t.before.Input, Cached: t.usage.Cached - t.before.Cached, Output: t.usage.Output - t.before.Output}
	}
	t.emit(map[string]any{"type": "turn.completed", "usage": map[string]any{
		"input_tokens": used.Input, "cached_input_tokens": used.Cached, "output_tokens": used.Output,
	}})
}

// failure is why a server that exited without an error still has no answer, if so.
func (t *serverTurn) failure() error {
	if t.problem != "" {
		return errors.New(t.problem)
	}
	if !t.finished {
		return errors.New("the Codex app server ended before its turn did")
	}
	return nil
}

type serverItem struct {
	ID               string          `json:"id"`
	Type             string          `json:"type"`
	ClientID         string          `json:"clientId"`
	Text             string          `json:"text"`
	Status           string          `json:"status"`
	Command          string          `json:"command"`
	AggregatedOutput string          `json:"aggregatedOutput"`
	ExitCode         *int            `json:"exitCode"`
	Server           string          `json:"server"`
	Tool             string          `json:"tool"`
	Arguments        json.RawMessage `json:"arguments"`
	Result           json.RawMessage `json:"result"`
	Query            string          `json:"query"`
	Changes          []struct {
		Path string `json:"path"`
	} `json:"changes"`
}

func (t *serverTurn) readItem(event string, raw json.RawMessage) {
	var item serverItem
	if err := json.Unmarshal(raw, &item); err != nil {
		log.Warn("⚠️ Could not read an item from the Codex app server: %v", err)
		return
	}
	if item.Type == "userMessage" {
		if event == "item.started" && item.ClientID != "" {
			t.steering.MarkConsumed(item.ClientID)
			t.emit(map[string]any{"type": clients.CodexSteeredLine})
		}
		return
	}
	if told := item.asExecItem(); told != nil {
		t.emit(map[string]any{"type": event, "item": told})
	}
}

// asExecItem is the item as `codex exec` prints it, or nil for one it leaves out.
func (i serverItem) asExecItem() map[string]any {
	status := i.Status
	if status == "inProgress" {
		status = "in_progress"
	}
	switch i.Type {
	case "agentMessage":
		return map[string]any{"id": i.ID, "type": "agent_message", "text": i.Text}
	case "reasoning":
		return map[string]any{"id": i.ID, "type": "reasoning"}
	case "commandExecution":
		return map[string]any{
			"id": i.ID, "type": "command_execution", "command": i.Command, "aggregated_output": i.AggregatedOutput, "exit_code": i.ExitCode, "status": status,
		}
	case "fileChange":
		return map[string]any{"id": i.ID, "type": "file_change", "changes": i.Changes, "status": status}
	case "mcpToolCall":
		return map[string]any{"id": i.ID, "type": "mcp_tool_call", "server": i.Server, "tool": i.Tool, "arguments": i.Arguments, "result": i.Result, "status": status}
	case "webSearch":
		return map[string]any{"id": i.ID, "type": "web_search", "query": i.Query}
	case "collabAgentToolCall":
		return map[string]any{"id": i.ID, "type": "collab_tool_call", "tool": i.Tool, "status": status}
	default:
		return nil
	}
}

func (t *serverTurn) emit(event map[string]any) {
	line, err := json.Marshal(event)
	if err != nil {
		log.Warn("⚠️ Could not encode a Codex event: %v", err)
		return
	}
	t.keep(line)
	if t.onLine != nil {
		t.onLine(line)
	}
}

func (t *serverTurn) keep(line []byte) {
	t.output.Write(line)
	t.output.WriteByte('\n')
}
