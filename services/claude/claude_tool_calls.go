package claude

import (
	"bytes"
	"encoding/json"

	"nairid/services"
)

// toolCallReader pairs each tool_use with its tool_result, those of subagents included. Like the progress
// tracker, it is for one reader.
type toolCallReader struct {
	started map[string]services.ToolCall
}

func newToolCallReader() *toolCallReader {
	return &toolCallReader{started: map[string]services.ToolCall{}}
}

func (r *toolCallReader) finishedIn(line []byte) []services.ToolCall {
	if !bytes.Contains(line, []byte(`"tool_use"`)) && !bytes.Contains(line, []byte(`"tool_result"`)) {
		return nil
	}
	var msg struct {
		Type    string `json:"type"`
		Message struct {
			Content []json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(line, &msg); err != nil {
		return nil
	}
	var finished []services.ToolCall
	for _, raw := range msg.Message.Content {
		var block struct {
			Type      string          `json:"type"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     json.RawMessage `json:"input"`
			ToolUseID string          `json:"tool_use_id"`
			IsError   bool            `json:"is_error"`
			Content   json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(raw, &block); err != nil {
			continue
		}
		if msg.Type == "assistant" && block.Type == "tool_use" {
			r.started[block.ID] = services.ToolCall{Name: block.Name, Input: toolInputText(block.Input)}
			continue
		}
		call, known := r.started[block.ToolUseID]
		if msg.Type != "user" || block.Type != "tool_result" || !known {
			continue
		}
		delete(r.started, block.ToolUseID)
		call.Output, call.Failed = string(block.Content), block.IsError
		finished = append(finished, call)
	}
	return finished
}

// toolInputText is the command of a shell call as the shell gets it, and the JSON of any other input.
func toolInputText(input json.RawMessage) string {
	var shell struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(input, &shell); err == nil && shell.Command != "" {
		return shell.Command
	}
	return string(input)
}
