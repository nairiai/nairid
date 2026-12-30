package codex

import (
	"bytes"
	"encoding/json"

	"nairid/services"
)

func finishedToolCallsIn(line []byte) []services.ToolCall {
	if !bytes.Contains(line, []byte(`"item.completed"`)) {
		return nil
	}
	var msg struct {
		Type string `json:"type"`
		Item struct {
			Type             string          `json:"type"`
			Command          string          `json:"command"`
			AggregatedOutput string          `json:"aggregated_output"`
			ExitCode         *int            `json:"exit_code"`
			Tool             string          `json:"tool"`
			Arguments        json.RawMessage `json:"arguments"`
			Result           json.RawMessage `json:"result"`
			Status           string          `json:"status"`
		} `json:"item"`
	}
	if err := json.Unmarshal(line, &msg); err != nil || msg.Type != "item.completed" {
		return nil
	}
	item := msg.Item
	failed := item.Status != "completed" || (item.ExitCode != nil && *item.ExitCode != 0)
	switch item.Type {
	case "command_execution":
		return []services.ToolCall{{Name: item.Type, Input: item.Command, Output: item.AggregatedOutput, Failed: failed}}
	case "mcp_tool_call":
		return []services.ToolCall{{Name: item.Tool, Input: string(item.Arguments), Output: string(item.Result), Failed: failed}}
	default:
		return nil
	}
}
