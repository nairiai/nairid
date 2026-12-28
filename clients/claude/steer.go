package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"

	"github.com/google/uuid"

	"nairid/clients"
	"nairid/core/log"
)

// minClaudeForSteering is the oldest Claude Code tested to read messages from stdin while it works, and to name
// each one in its output once it has read it.
var minClaudeForSteering = [3]int{2, 1, 308}

var (
	steeringOnce   sync.Once
	steeringCached bool
)

func claudeTakesSteering(ctx context.Context) bool {
	steeringOnce.Do(func() {
		steeringCached = clients.CLIVersionAtLeast(ctx, "Claude Code", runClaudeVersion, clients.ClaudeCodeVersionLine, minClaudeForSteering)
		if !steeringCached {
			log.Info("Claude Code is older than 2.1.308 or its version is unknown; messages sent during a turn wait for it to end")
		}
	})
	return steeringCached
}

// steerableInput speaks to a Claude Code run through its stdin. It is closed at the first result: Claude Code
// still answers what it was given before that, and then exits.
type steerableInput struct {
	steering *clients.Steering
	stdin    io.WriteCloser

	mu      sync.Mutex
	ids     map[string]string // uuid of a line → id of its message
	writing bool
	closed  bool
}

func newSteerableInput(steering *clients.Steering, stdin io.WriteCloser) *steerableInput {
	return &steerableInput{steering: steering, stdin: stdin, ids: map[string]string{}}
}

// start sends the turn's own prompt, and only then lets other messages in.
func (in *steerableInput) start(prompt string) {
	go func() {
		if err := in.write(uuid.NewString(), prompt); err != nil {
			log.Warn("⚠️ Could not give Claude Code its prompt: %v", err)
			return
		}
		in.steering.Open(in.deliver)
	}()
}

func (in *steerableInput) deliver(id, prompt string) error {
	lineID := uuid.NewString()
	in.mu.Lock()
	in.ids[lineID] = id
	in.mu.Unlock()
	return in.write(lineID, prompt)
}

type inputLine struct {
	Type    string       `json:"type"`
	UUID    string       `json:"uuid"`
	Message inputMessage `json:"message"`
}

type inputMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// write never holds mu while it waits for Claude Code to read, so the output is still read meanwhile.
func (in *steerableInput) write(lineID, prompt string) error {
	line, err := json.Marshal(inputLine{Type: "user", UUID: lineID, Message: inputMessage{Role: "user", Content: prompt}})
	if err != nil {
		return fmt.Errorf("failed to encode the message: %w", err)
	}
	in.mu.Lock()
	if in.closed {
		in.mu.Unlock()
		return clients.ErrSteeringClosed
	}
	in.writing = true
	in.mu.Unlock()

	_, err = in.stdin.Write(append(line, '\n'))

	in.mu.Lock()
	defer in.mu.Unlock()
	in.writing = false
	if in.closed {
		_ = in.stdin.Close()
	}
	return err
}

func (in *steerableInput) close() {
	in.steering.Close()
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.closed {
		return
	}
	in.closed = true
	if !in.writing {
		_ = in.stdin.Close()
	}
}

var (
	resultMark = []byte(`"result"`)
	replayMark = []byte(`"isReplay"`)
)

// watch follows the output for the messages Claude Code has read and for the end of its answer.
func (in *steerableInput) watch(line []byte) {
	if !bytes.Contains(line, resultMark) && !bytes.Contains(line, replayMark) {
		return
	}
	var event struct {
		Type     string `json:"type"`
		UUID     string `json:"uuid"`
		IsReplay bool   `json:"isReplay"`
	}
	if err := json.Unmarshal(line, &event); err != nil {
		return
	}
	if event.Type == "result" {
		in.close()
		return
	}
	if event.Type != "user" || !event.IsReplay {
		return
	}
	in.mu.Lock()
	id, steered := in.ids[event.UUID]
	in.mu.Unlock()
	if steered {
		in.steering.MarkConsumed(id)
	}
}
