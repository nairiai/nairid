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

	// MemorySectionHead starts every section. A file or block without it is the user's, and is left alone.
	MemorySectionHead = "# Memory\nAuto-generated from ~/.nairi/memory/. Edit there, not here.\n"
)

// harnessFilesMu keeps the rules step and a memory sync, which write the same files, apart.
var harnessFilesMu sync.Mutex

// WriteMemorySection puts section where the agent's harness loads it at the start of every conversation: a rules
// file of its own for Claude Code, the end of the global AGENTS.md for Codex and OpenCode. "" takes it out again.
// The rules step keeps a section that is there. A rules file of that name that nairid did not write is an error.
func WriteMemorySection(agentType, targetHomeDir, section string) error {
	homeDir, err := resolveHomeDir(targetHomeDir)
	if err != nil {
		return err
	}
	harnessFilesMu.Lock()
	defer harnessFilesMu.Unlock()
	switch agentType {
	case "claude":
		return writeClaudeMemoryRule(claudeMemoryRulePath(homeDir), section)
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

func writeClaudeMemoryRule(path, section string) error {
	existing, err := readFileAsTargetUser(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to read %s: %w", path, err)
	}
	if err == nil && !strings.HasPrefix(string(existing), MemorySectionHead) {
		if section == "" {
			return nil
		}
		return fmt.Errorf("%s is not nairid's, rename it to give the agent its memory", path)
	}
	return writeOrRemove(path, section)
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

// withMemorySection is text with section after it, between markers. Markers in the section itself, which can come
// from MEMORY.md, are changed, so that the block always ends at the first end marker.
func withMemorySection(text, section string) string {
	if section == "" {
		return text
	}
	if text != "" {
		text += "\n\n"
	}
	section = strings.ReplaceAll(section, "<!-- nairi-memory:", "<!-- nairi-memory ")
	return text + memorySectionStart + "\n" + section + "\n" + memorySectionEnd + "\n"
}

// splitMemorySection undoes withMemorySection. Only a whole block as nairid writes it counts: an example in the
// user's text, or a marker on its own, stays.
func splitMemorySection(text string) (rest, section string) {
	const start = memorySectionStart + "\n" + MemorySectionHead
	for from := len(text); ; {
		at := strings.LastIndex(text[:from], start)
		if at < 0 {
			return text, ""
		}
		from = at + len(start) - 1 // the next search finds only blocks before this one
		before, after := text[:at], text[at+len(memorySectionStart+"\n"):]
		section, tail, whole := strings.Cut(after, "\n"+memorySectionEnd)
		if whole && (before == "" || strings.HasSuffix(before, "\n\n")) {
			return strings.TrimSuffix(before, "\n\n") + strings.TrimPrefix(tail, "\n"), section
		}
	}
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
