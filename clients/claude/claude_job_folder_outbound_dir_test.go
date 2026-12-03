//go:build !windows

package claude

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nairid/clients"
)

// In secure mode a job laid out in a job folder starts Claude Code in the job folder, and the only folder named
// on its command line is the job's own outbound folder, once, as for a job in one repo.
func TestClaudeSecureModeInAJobFolderStartsThereAndAddsOnlyTheOutboundDir(t *testing.T) {
	stubClaudeVersion(t, "2.1.334 (Claude Code)\n", nil)
	jobFolder := filepath.Join(t.TempDir(), ".eksec_jobs", "backend-bot", "j1")
	if err := os.MkdirAll(jobFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	outbound := filepath.Join(t.TempDir(), "attachments", "j1")
	bin := t.TempDir()
	script := "#!/bin/sh\npwd -P > '" + filepath.Join(bin, "cwd") + "'\nprintf '%s\\n' \"$@\" > '" + filepath.Join(bin, "argv") + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	read := func(t *testing.T, name string) []string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(bin, name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
	run := func(t *testing.T, resume bool, outboundDir string) (cwd string, argv []string) {
		t.Helper()
		client := NewClaudeClient("acceptEdits", func() []string { return []string{"mcp__nairi"} })
		options := &clients.ClaudeOptions{WorkDir: jobFolder, OutboundDir: outboundDir}
		var err error
		if resume {
			_, err = client.ContinueSession(context.Background(), "sess_1", outboundTestPrompt, options, nil)
		} else {
			_, err = client.StartNewSession(context.Background(), outboundTestPrompt, options, nil)
		}
		if err != nil {
			t.Fatal(err)
		}
		return read(t, "cwd")[0], read(t, "argv")
	}
	realJobFolder, err := filepath.EvalSymlinks(jobFolder)
	if err != nil {
		t.Fatal(err)
	}
	for _, resume := range []bool{false, true} {
		t.Run(turnName(resume), func(t *testing.T) {
			_, without := run(t, resume, "")
			cwd, with := run(t, resume, outbound)

			if cwd != realJobFolder {
				t.Errorf("Claude Code started in %s, want the job folder %s", cwd, realJobFolder)
			}
			at := slices.Index(with, "--add-dir")
			if at < 0 || with[at+1] != outbound || slices.Index(with[at+1:], "--add-dir") >= 0 {
				t.Fatalf("want exactly one --add-dir %s in %q", outbound, with)
			}
			if rest := slices.Delete(slices.Clone(with), at, at+2); !slices.Equal(rest, without) {
				t.Errorf("the command changed besides one --add-dir:\n got %q\nwant %q", rest, without)
			}
			if !strings.HasPrefix(with[at+2], "--") {
				t.Errorf("--add-dir %s is followed by %q, not by another flag", outbound, with[at+2])
			}
			if mode := slices.Index(with, "--permission-mode"); mode < 0 || with[mode+1] != "acceptEdits" || slices.Contains(with, "--dangerously-skip-permissions") {
				t.Errorf("secure mode lost its permission mode: %q", with)
			}
			for _, closed := range []string{jobFolder, filepath.Dir(outbound), filepath.Dir(jobFolder)} {
				if slices.Contains(with, closed) {
					t.Errorf("%s is named in %q", closed, with)
				}
			}
		})
	}
}
