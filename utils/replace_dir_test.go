package utils

import (
	"archive/zip"
	"bytes"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"nairid/core/log"
)

// extractZipDirectly extracts as nairid's own user, as a self-hosted agent does.
func extractZipDirectly(zipPath, dir string) error {
	return extractZip(zipPath, dir, (&dirWriter{root: dir}).writeFile)
}

// runAsSelf stands in for sudo: it runs the command as the test's user and records who it ran as.
func runAsSelf(t *testing.T, homes string) *[]string {
	t.Helper()
	var ranAs []string
	stubAgentUser(t, homes, func(user string, args ...string) *exec.Cmd {
		ranAs = append(ranAs, user)
		return exec.Command(args[0], args[1:]...)
	})
	return &ranAs
}

func writeTree(w *dirWriter, root string) error {
	if err := w.writeFile(filepath.Join(root, "a", "SKILL.md"), []byte("# A"), 0644); err != nil {
		return err
	}
	if err := w.writeFile(filepath.Join(root, "a", "scripts", "run.sh"), []byte("#!/bin/sh\necho a"), 0755); err != nil {
		return err
	}
	if err := w.writeFile(filepath.Join(root, "a", "secret.txt"), []byte("s"), 0600); err != nil {
		return err
	}
	if err := w.writeFile(filepath.Join(root, "a", "shared.txt"), []byte("w"), 0666); err != nil {
		return err
	}
	return w.writeFile(filepath.Join(root, ".marker"), nil, 0644)
}

// treeSubdirs are the dirs writeTree's caller asks for up front: one with files, one empty.
func treeSubdirs(root string) []string {
	return []string{filepath.Join(root, "a"), filepath.Join(root, "empty")}
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Errorf("stat %s: %v", path, err)
		return
	}
	if info.Mode().Perm() != want {
		t.Errorf("%s mode = %o, want %o", path, info.Mode().Perm(), want)
	}
}

func assertContent(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Errorf("%s = %q, %v; want %q", path, got, err, want)
	}
}

func TestReplaceDirAsTargetUser_AgentHomeIsOneCallWithTodaysModes(t *testing.T) {
	homes := t.TempDir()
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	ranAs := runAsSelf(t, homes)
	dir := filepath.Join(homes, "agentrunner", ".claude", "skills")
	if err := os.MkdirAll(filepath.Join(dir, "stale"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stale", "SKILL.md"), []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}

	err := replaceDirAsTargetUser(dir, treeSubdirs(dir), "2 skill(s)", nil, func(w *dirWriter) error { return writeTree(w, dir) })

	if err != nil {
		t.Fatalf("replaceDirAsTargetUser: %v", err)
	}
	if !slices.Equal(*ranAs, []string{"agentrunner"}) {
		t.Errorf("ran as %v, want one call as agentrunner", *ranAs)
	}
	if _, err := os.Stat(filepath.Join(dir, "stale")); !os.IsNotExist(err) {
		t.Errorf("stale skill should be gone, stat err = %v", err)
	}
	assertContent(t, filepath.Join(dir, "a", "SKILL.md"), "# A")
	assertContent(t, filepath.Join(dir, "a", "scripts", "run.sh"), "#!/bin/sh\necho a")
	assertContent(t, filepath.Join(dir, ".marker"), "")
	// Dirs as mkdirAllAsTargetUser makes them; files as tee plus chmod left them.
	for _, d := range []string{dir, filepath.Join(dir, "a"), filepath.Join(dir, "a", "scripts"), filepath.Join(dir, "empty")} {
		assertMode(t, d, 0775)
	}
	assertMode(t, filepath.Join(dir, "a", "SKILL.md"), 0644)
	assertMode(t, filepath.Join(dir, "a", "scripts", "run.sh"), 0755)
	assertMode(t, filepath.Join(dir, "a", "secret.txt"), 0600)
	assertMode(t, filepath.Join(dir, "a", "shared.txt"), 0666)
}

// The agent's home is setgid on the managed image, so new dirs and files there share its group.
func TestReplaceDirAsTargetUser_AgentHomeKeepsInheritedSetgid(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("BSD dirs don't pass the setgid bit down")
	}
	homes := t.TempDir()
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	runAsSelf(t, homes)
	home := filepath.Join(homes, "agentrunner")
	if err := os.MkdirAll(home, 0775); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home, 0775|os.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".claude", "skills")

	err := replaceDirAsTargetUser(dir, treeSubdirs(dir), "2 skill(s)", nil, func(w *dirWriter) error { return writeTree(w, dir) })

	if err != nil {
		t.Fatalf("replaceDirAsTargetUser: %v", err)
	}
	for _, d := range []string{filepath.Join(home, ".claude"), dir, filepath.Join(dir, "a"), filepath.Join(dir, "a", "scripts"), filepath.Join(dir, "empty")} {
		if info, err := os.Stat(d); err != nil || info.Mode()&os.ModeSetgid == 0 {
			t.Errorf("%s should keep the setgid bit, got %v, %v", d, info, err)
		}
	}
}

func TestReplaceDirAsTargetUser_FailureNamesDirAndStderrWithoutHanging(t *testing.T) {
	homes := t.TempDir()
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	stubAgentUser(t, homes, func(string, ...string) *exec.Cmd {
		return exec.Command("sh", "-c", "echo 'rm: cannot remove skills' >&2; exit 1")
	})
	dir := filepath.Join(homes, "agentrunner", ".claude", "skills")

	// More than a pipe buffer, so writes hit the closed pipe after the command exits.
	err := replaceDirAsTargetUser(dir, nil, "1 skill(s)", nil, func(w *dirWriter) error {
		return w.writeFile(filepath.Join(dir, "big", "data.bin"), make([]byte, 1<<20), 0644)
	})

	if err == nil || !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "rm: cannot remove skills") {
		t.Errorf("error = %v; want one naming %s with the command's stderr", err, dir)
	}
}

func TestReplaceDirAsTargetUser_FillErrorIsReturned(t *testing.T) {
	homes := t.TempDir()
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	runAsSelf(t, homes)
	dir := filepath.Join(homes, "agentrunner", ".claude", "rules")

	err := replaceDirAsTargetUser(dir, nil, "1 rule(s)", nil, func(w *dirWriter) error {
		return w.writeFile(filepath.Join(homes, "elsewhere", "x.md"), []byte("x"), 0644)
	})

	if err == nil || !strings.Contains(err.Error(), "is outside") {
		t.Errorf("error = %v; want a path outside the directory refused", err)
	}
}

func TestReplaceDirAsTargetUser_DirectOutsideAgentHome(t *testing.T) {
	for name, execUser := range map[string]string{"self-hosted": "", "outside the agent's home": "agentrunner"} {
		t.Run(name, func(t *testing.T) {
			homes := t.TempDir()
			t.Setenv("AGENT_EXEC_USER", execUser)
			ranAs := runAsSelf(t, filepath.Join(homes, "home"))
			dir := filepath.Join(homes, "nairid", ".claude", "skills")

			err := replaceDirAsTargetUser(dir, treeSubdirs(dir), "2 skill(s)", nil, func(w *dirWriter) error { return writeTree(w, dir) })

			if err != nil {
				t.Fatalf("replaceDirAsTargetUser: %v", err)
			}
			if len(*ranAs) != 0 {
				t.Errorf("ran as %v, want direct writes", *ranAs)
			}
			assertContent(t, filepath.Join(dir, "a", "SKILL.md"), "# A")
			if info, err := os.Stat(filepath.Join(dir, "a", "scripts", "run.sh")); err != nil || info.Mode().Perm()&0100 == 0 {
				t.Errorf("run.sh should be executable, got %v, %v", info, err)
			}
			if _, err := os.Stat(filepath.Join(dir, "empty")); err != nil {
				t.Errorf("empty dir: %v", err)
			}
		})
	}
}

func TestSkillsProcessors_AgentHomeIsOneCall(t *testing.T) {
	processors := map[string]struct {
		processor SkillsProcessor
		skillsDir string
	}{
		"Claude Code": {NewClaudeCodeSkillsProcessor(), filepath.Join(".claude", "skills")},
		"OpenCode":    {NewOpenCodeSkillsProcessor(), filepath.Join(".config", "opencode", "skill")},
		"Codex":       {NewCodexSkillsProcessor(), filepath.Join(".codex", "skills")},
	}
	for name, tc := range processors {
		t.Run(name, func(t *testing.T) {
			homes := t.TempDir()
			home := filepath.Join(homes, "agentrunner")
			t.Setenv("HOME", t.TempDir())
			t.Setenv("AGENT_EXEC_USER", "agentrunner")
			ranAs := runAsSelf(t, homes)
			skillsSrc, err := GetEksecdSkillsDir()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(skillsSrc, 0755); err != nil {
				t.Fatal(err)
			}
			writeSkillZip(t, filepath.Join(skillsSrc, "deploy-a1b2c3.zip"), map[string]os.FileMode{"deploy/SKILL.md": 0644, "deploy/scripts/run.sh": 0755})
			writeSkillZip(t, filepath.Join(skillsSrc, "review-d4e5f6.zip"), map[string]os.FileMode{"SKILL.md": 0644, "notes.md": 0664})
			if err := os.WriteFile(filepath.Join(skillsSrc, "broken-g7h8i9.zip"), []byte("not a zip"), 0644); err != nil {
				t.Fatal(err)
			}

			if err := tc.processor.ProcessSkills(home); err != nil {
				t.Fatalf("ProcessSkills: %v", err)
			}

			if !slices.Equal(*ranAs, []string{"agentrunner"}) {
				t.Errorf("ran as %v, want one call as agentrunner", *ranAs)
			}
			skills := filepath.Join(home, tc.skillsDir)
			assertContent(t, filepath.Join(skills, "deploy", "SKILL.md"), "deploy/SKILL.md")
			assertContent(t, filepath.Join(skills, "review", "SKILL.md"), "SKILL.md")
			assertMode(t, filepath.Join(skills, "deploy", "scripts", "run.sh"), 0755)
			assertMode(t, filepath.Join(skills, "deploy", "SKILL.md"), 0644)
			assertMode(t, filepath.Join(skills, "review", "notes.md"), 0664)
			// A bad ZIP still gets its directory, as before, and doesn't stop the others.
			assertMode(t, filepath.Join(skills, "broken"), 0775)
		})
	}
}

func TestClaudeCodeRulesProcessor_AgentHomeIsOneCall(t *testing.T) {
	homes := t.TempDir()
	home := filepath.Join(homes, "agentrunner")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	ranAs := runAsSelf(t, homes)
	rulesSrc, err := GetEksecdRulesDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rulesSrc, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"style.md", "tests.md"} {
		if err := os.WriteFile(filepath.Join(rulesSrc, name), []byte("# "+name), 0644); err != nil {
			t.Fatal(err)
		}
	}

	if err := NewClaudeCodeRulesProcessor("").ProcessRules(home); err != nil {
		t.Fatalf("ProcessRules: %v", err)
	}

	if !slices.Equal(*ranAs, []string{"agentrunner"}) {
		t.Errorf("ran as %v, want one call as agentrunner", *ranAs)
	}
	rules := filepath.Join(home, ".claude", "rules")
	assertContent(t, filepath.Join(rules, "style.md"), "# style.md")
	assertContent(t, filepath.Join(rules, "tests.md"), "# tests.md")
	assertContent(t, filepath.Join(rules, claudeRulesMarker), "")
	assertMode(t, rules, 0775)
	assertMode(t, filepath.Join(rules, "style.md"), 0644)
}

// lockStaleFile leaves a file under dir that can't be removed, as a dir rm -rf can't empty.
func lockStaleFile(t *testing.T, dir string) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root removes read-only dirs")
	}
	locked := filepath.Join(dir, "stale", "locked")
	if err := os.MkdirAll(locked, 0755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(locked, "keep.txt")
	if err := os.WriteFile(stale, []byte("stale"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0755) })
	return stale
}

// deployHomes gives the agent's home with sudo stubbed, or a self-hosted home.
func deployHomes(t *testing.T, asAgent bool) string {
	t.Helper()
	homes := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	if !asAgent {
		t.Setenv("AGENT_EXEC_USER", "")
		return filepath.Join(homes, "self-hosted")
	}
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	runAsSelf(t, homes)
	return filepath.Join(homes, "agentrunner")
}

func TestSkillsDeploy_DirThatCantBeEmptiedWarnsAndDeploysOverIt(t *testing.T) {
	for name, asAgent := range map[string]bool{"agent's home": true, "self-hosted": false} {
		t.Run(name, func(t *testing.T) {
			home := deployHomes(t, asAgent)
			stale := lockStaleFile(t, filepath.Join(home, ".claude", "skills"))
			skillsSrc, err := GetEksecdSkillsDir()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(skillsSrc, 0755); err != nil {
				t.Fatal(err)
			}
			writeSkillZip(t, filepath.Join(skillsSrc, "deploy-a1b2c3.zip"), map[string]os.FileMode{"deploy/SKILL.md": 0644, "deploy/run.sh": 0755})
			var logged bytes.Buffer
			log.SetWriterWithLevel(&logged, slog.LevelInfo)
			t.Cleanup(func() { log.SetWriterWithLevel(os.Stdout, slog.Level(1000)) })

			if err := NewClaudeCodeSkillsProcessor().ProcessSkills(home); err != nil {
				t.Fatalf("ProcessSkills: %v", err)
			}

			assertContent(t, filepath.Join(home, ".claude", "skills", "deploy", "SKILL.md"), "deploy/SKILL.md")
			assertContent(t, stale, "stale")
			if !strings.Contains(logged.String(), "Failed to remove existing skills directory") || !strings.Contains(logged.String(), "keep.txt") {
				t.Errorf("want a warning naming what couldn't be removed, got log %q", logged.String())
			}
		})
	}
}

func TestClaudeCodeRulesProcessor_DirThatCantBeEmptiedFails(t *testing.T) {
	for name, asAgent := range map[string]bool{"agent's home": true, "self-hosted": false} {
		t.Run(name, func(t *testing.T) {
			home := deployHomes(t, asAgent)
			lockStaleFile(t, filepath.Join(home, ".claude", "rules"))
			rulesSrc, err := GetEksecdRulesDir()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(rulesSrc, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(rulesSrc, "style.md"), []byte("# style"), 0644); err != nil {
				t.Fatal(err)
			}

			err = NewClaudeCodeRulesProcessor("").ProcessRules(home)

			if err == nil || !strings.Contains(err.Error(), "keep.txt") {
				t.Errorf("error = %v; want the deploy refused, naming what couldn't be removed", err)
			}
			if _, err := os.Stat(filepath.Join(home, ".claude", "rules", "style.md")); !os.IsNotExist(err) {
				t.Errorf("no rule should be written over a dir that wasn't emptied, stat err = %v", err)
			}
		})
	}
}

// writeSkillZip writes a ZIP whose entries hold their own names, with the given modes.
func writeSkillZip(t *testing.T, zipPath string, entries map[string]os.FileMode) {
	t.Helper()
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	zw := zip.NewWriter(f)
	for name, mode := range entries {
		header := &zip.FileHeader{Name: name, Method: zip.Deflate}
		header.SetMode(mode)
		w, err := zw.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}
