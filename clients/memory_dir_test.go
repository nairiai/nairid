package clients

import (
	"context"
	"slices"
	"testing"
)

func TestMemoryTurnsOffClaudesOwn(t *testing.T) {
	t.Setenv("AGENT_EXEC_USER", "")
	t.Setenv(disableAutoMemoryVariable, "0")
	t.Cleanup(func() { SetMemoryDir("") })
	has := func(name, entry string) bool {
		return slices.Contains(BuildAgentCommandWithContext(context.Background(), name).Env, entry)
	}
	const off, own = disableAutoMemoryVariable + "=1", disableAutoMemoryVariable + "=0"
	if has("claude", off) || !has("claude", own) {
		t.Error("changed the variable while memory is off")
	}
	SetMemoryDir("/home/agent/.nairi/memory")
	if !has("claude", off) || has("claude", own) || has("codex", off) {
		t.Error("want the variable set to 1 for claude only")
	}
}
