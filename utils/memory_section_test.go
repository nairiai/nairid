package utils

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testSection = "# Memory\n<memory_md>\n" + memorySectionEnd + "\n</memory_md>"

func readOrEmpty(path string) string {
	content, _ := os.ReadFile(path)
	return string(content)
}

// memoryHome is a home folder with one or no rule to deploy to it.
func memoryHome(t *testing.T) (home string, setRule func(text string)) {
	t.Helper()
	nairidHome := t.TempDir()
	t.Setenv("HOME", nairidHome)
	t.Setenv("AGENT_EXEC_USER", "")
	rule := filepath.Join(nairidHome, ".config", "nairid", "rules", "rule.md")
	return t.TempDir(), func(text string) {
		t.Helper()
		if text == "" {
			if err := os.Remove(rule); err != nil {
				t.Fatal(err)
			}
			return
		}
		if err := os.MkdirAll(filepath.Dir(rule), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(rule, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestMemorySection_Claude(t *testing.T) {
	home, setRule := memoryHome(t)
	rules := filepath.Join(home, ".claude", "rules")
	section := filepath.Join(rules, "nairi-memory.md")
	own := filepath.Join(rules, "own.md")
	must(t, os.MkdirAll(rules, 0o755))
	must(t, os.WriteFile(own, []byte("own"), 0o644))
	process := func() { t.Helper(); must(t, NewClaudeCodeRulesProcessor("").ProcessRules(home)) }

	must(t, WriteMemorySection("claude", home, testSection))
	process()
	if readOrEmpty(section) != testSection || readOrEmpty(own) != "own" {
		t.Fatal("without rules, the section or the user's own rule is gone")
	}

	setRule("Be kind.")
	process()
	if readOrEmpty(section) != testSection || readOrEmpty(filepath.Join(rules, "rule.md")) != "Be kind." {
		t.Fatal("the rules step did not keep the section beside the rule")
	}
	setRule("")
	process()
	if readOrEmpty(section) != testSection || readOrEmpty(filepath.Join(rules, "rule.md")) != "" {
		t.Fatal("the last rule's removal did not leave just the section")
	}
	// The folder is the user's again.
	must(t, os.WriteFile(own, []byte("own"), 0o644))
	process()
	must(t, WriteMemorySection("claude", home, ""))
	must(t, WriteMemorySection("claude", home, ""))
	if readOrEmpty(section) != "" || readOrEmpty(own) != "own" {
		t.Fatal("turning memory off did not remove just the section")
	}
}

func TestMemorySection_AgentsMd(t *testing.T) {
	for agentType, tt := range map[string]struct {
		path      string
		processor RulesProcessor
	}{
		"codex":    {".codex/AGENTS.md", NewCodexRulesProcessor()},
		"opencode": {".config/opencode/AGENTS.md", NewOpenCodeRulesProcessor("")},
	} {
		t.Run(agentType, func(t *testing.T) {
			home, setRule := memoryHome(t)
			path := filepath.Join(home, filepath.FromSlash(tt.path))
			write := func(section string) { t.Helper(); must(t, WriteMemorySection(agentType, home, section)) }
			process := func() { t.Helper(); must(t, tt.processor.ProcessRules(home)) }

			must(t, os.MkdirAll(filepath.Dir(path), 0o755))
			must(t, os.WriteFile(path, nil, 0o600))
			write("")
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("the user's empty file is gone: %v", err)
			}

			write(testSection)
			process()
			if _, section := splitMemorySection(readOrEmpty(path)); section != testSection {
				t.Fatalf("got %q", readOrEmpty(path))
			}
			write("")
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("the file nairid made for the section is still there")
			}

			for _, own := range []string{"Mine", "Mine\n", "Mine\n\n\n"} {
				must(t, os.WriteFile(path, []byte(own), 0o600))
				write("old")
				write(testSection)
				process()
				if got := readOrEmpty(path); !strings.HasPrefix(got, own) || strings.Contains(got, "old") {
					t.Fatalf("got %q", got)
				}
				must(t, os.WriteFile(path, []byte(readOrEmpty(path)+"added later\n"), 0o600))
				write(testSection)
				write("")
				if got := readOrEmpty(path); got != own+"added later\n" {
					t.Fatalf("got %q, want the user's text back", got)
				}
			}
			must(t, os.Remove(path))

			setRule("Be kind.")
			process()
			withRules := readOrEmpty(path)
			write(testSection)
			process()
			if got := readOrEmpty(path); got != withMemorySection(withRules, testSection) {
				t.Fatalf("got %q", got)
			}
			setRule("")
			process()
			if got := readOrEmpty(path); got != withMemorySection("", testSection) {
				t.Fatalf("got %q, want only the section", got)
			}
			setRule("Be kind.")
			process()
			write("")
			if got := readOrEmpty(path); got != withRules {
				t.Fatalf("got %q, want only the rules", got)
			}
		})
	}
}
