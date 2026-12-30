package opencode

import (
	"bytes"
	"encoding/json"

	"nairid/services"
)

func finishedToolCallsIn(line []byte) []services.ToolCall {
	if !bytes.Contains(line, []byte(`"tool_use"`)) {
		return nil
	}
	var msg struct {
		Type string `json:"type"`
		Part struct {
			Tool  string `json:"tool"`
			State struct {
				Status   string          `json:"status"`
				Input    json.RawMessage `json:"input"`
				Output   string          `json:"output"`
				Metadata struct {
					Exit *int `json:"exit"`
				} `json:"metadata"`
			} `json:"state"`
		} `json:"part"`
	}
	if err := json.Unmarshal(line, &msg); err != nil || msg.Type != "tool_use" {
		return nil
	}
	state := msg.Part.State
	if state.Status != "completed" && state.Status != "error" {
		return nil
	}
	var shell struct {
		Command string `json:"command"`
	}
	input := string(state.Input)
	if err := json.Unmarshal(state.Input, &shell); err == nil && shell.Command != "" {
		input = shell.Command
	}
	failed := state.Status == "error" || (state.Metadata.Exit != nil && *state.Metadata.Exit != 0)
	return []services.ToolCall{{Name: msg.Part.Tool, Input: input, Output: state.Output, Failed: failed}}
}
