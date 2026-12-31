package utils

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	claudeMemoryRule = "nairi-memory.md"

	memorySectionStart = "<!-- nairi-memory:start -->"
	memorySectionEnd   = "<!-- nairi-memory:end -->"
)

// harnessFilesMu keeps the rules step and a memory sync, which write the same files, apart.
var harnessFilesMu sync.Mutex

// WriteMemorySection puts section where the agent's harness loads it at the start of every conversation: a rules
// file of its own for Claude Code, the end of the global AGENTS.md for Codex and OpenCode. "" takes it out again.
// The rules step keeps a section that is there.
func WriteMemorySection(agentType, targetHomeDir, section string) error {
	homeDir, err := resolveHomeDir(targetHomeDir)
	if err != nil {
		return err
	}
	harnessFilesMu.Lock()
	defer harnessFilesMu.Unlock()
	switch agentType {
	case "claude":
		return writeOrRemove(claudeMemoryRulePath(homeDir), section)
	case "codex":
		return writeAgentsMdMemory(codexAgentsMd(homeDir), section)
	case "opencode":
		return writeAgentsMdMemory(openCodeAgentsMd(homeDir), section)
	}
	return fmt.Errorf("unknown agent type: %s", agentType)
}

func claudeMemoryRulePath(homeDir string) string {
	return filepath.Join(homeDir, ".claude", "rules", claudeMemoryRule)
}

func codexAgentsMd(homeDir string) string { return filepath.Join(homeDir, ".codex", "AGENTS.md") }

func openCodeAgentsMd(homeDir string) string {
	return filepath.Join(homeDir, ".config", "opencode", "AGENTS.md")
}

func writeAgentsMdMemory(path, section string) error {
	existing, err := readFileAsTargetUser(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to read %s: %w", path, err)
	}
	rest, _ := splitMemorySection(string(existing))
	if section == "" && rest == string(existing) {
		return nil // no section to take out, so the file is the user's or the rules step's
	}
	return writeOrRemove(path, withMemorySection(rest, section))
}

// withMemorySection is text with section after it, between markers.
func withMemorySection(text, section string) string {
	if section == "" {
		return text
	}
	if text != "" {
		text += "\n\n"
	}
	return text + memorySectionStart + "\n" + section + "\n" + memorySectionEnd + "\n"
}

// splitMemorySection undoes withMemorySection. The section ends at the last end marker, as memory can hold one.
func splitMemorySection(text string) (rest, section string) {
	before, after, found := strings.Cut(text, memorySectionStart+"\n")
	if !found {
		return text, ""
	}
	end := strings.LastIndex(after, "\n"+memorySectionEnd)
	if end < 0 {
		return before + after, ""
	}
	tail := strings.TrimPrefix(after[end+len("\n"+memorySectionEnd):], "\n")
	return strings.TrimSuffix(before, "\n\n") + tail, after[:end]
}

// writeOrRemove makes the file at path hold content, and removes it when content is "". It writes nothing when the
// file is already so.
func writeOrRemove(path, content string) error {
	existing, err := readFileAsTargetUser(path)
	switch {
	case err != nil && !os.IsNotExist(err):
		return fmt.Errorf("failed to read %s: %w", path, err)
	case err != nil && content == "":
		return nil
	case err == nil && content != "" && string(existing) == content:
		return nil
	case content == "":
		if err := removeAllAsTargetUser(path); err != nil {
			return fmt.Errorf("failed to remove %s: %w", path, err)
		}
		return nil
	}
	if err := mkdirAllAsTargetUser(filepath.Dir(path)); err != nil {
		return fmt.Errorf("failed to create %s: %w", filepath.Dir(path), err)
	}
	if err := replaceFileAsTargetUser(path, []byte(content), 0o644); err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}
	return nil
}
