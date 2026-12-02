package codex

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nairid/clients"
	"nairid/internal/testsupport"
)

// fakeCodexThatRecordsItsFolder stands in for codex and writes the folder it runs in, then its arguments.
func fakeCodexThatRecordsItsFolder(t *testing.T) (record string) {
	t.Helper()
	bin := t.TempDir()
	record = filepath.Join(t.TempDir(), "record")
	script := "#!/bin/sh\npwd -P > '" + record + "'\nfor arg; do echo \"$arg\" >> '" + record + "'; done\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AGENT_EXEC_USER", "")
	return record
}

func physical(t *testing.T, dir string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestCodexStartsInTheJobsFolderOnEveryTurn(t *testing.T) {
	bootFolder, jobFolder := t.TempDir(), t.TempDir()
	runs := map[string]func(*CodexClient, *clients.CodexOptions) error{
		"a new session": func(c *CodexClient, options *clients.CodexOptions) error {
			_, err := c.StartNewSession(context.Background(), "fix the login test", options, nil)
			return err
		},
		"a resumed session": func(c *CodexClient, options *clients.CodexOptions) error {
			_, err := c.ContinueSession(context.Background(), "thread-1", "and the signup test", options, nil)
			return err
		},
	}
	for name, run := range runs {
		for _, tc := range []struct {
			name    string
			options *clients.CodexOptions
			want    string
		}{
			{name: "with the job's folder", options: &clients.CodexOptions{WorkDir: jobFolder}, want: jobFolder},
			{name: "with no folder, as before", options: &clients.CodexOptions{}, want: bootFolder},
			{name: "with no options, as before", options: nil, want: bootFolder},
		} {
			t.Run(name+" "+tc.name, func(t *testing.T) {
				record := fakeCodexThatRecordsItsFolder(t)
				logs := testsupport.CaptureLog(t)

				if err := run(NewCodexClient("bypassPermissions", bootFolder), tc.options); err != nil {
					t.Fatal(err)
				}

				content, err := os.ReadFile(record)
				if err != nil {
					t.Fatal(err)
				}
				lines := strings.Split(strings.TrimSpace(string(content)), "\n")
				if lines[0] != physical(t, tc.want) {
					t.Errorf("codex ran in %s, want %s", lines[0], tc.want)
				}
				if len(lines) < 3 || lines[1] != "-C" || lines[2] != tc.want {
					t.Errorf("codex got arguments %v, want them to start with -C %s", lines[1:], tc.want)
				}
				if !strings.Contains(logs.String(), "Codex command: [-C "+tc.want+" ") {
					t.Errorf("the log does not name the folder %s:\n%s", tc.want, logs.String())
				}
			})
		}
	}
}
