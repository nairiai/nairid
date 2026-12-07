package cursor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nairid/clients"
)

func TestCursorStartsInTheJobsFolderOnEveryTurn(t *testing.T) {
	jobFolder := t.TempDir()
	nairidFolder, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	runs := map[string]func(*clients.CursorOptions) error{
		"a new session": func(options *clients.CursorOptions) error {
			_, err := NewCursorClient().StartNewSession(context.Background(), "fix the login test", options)
			return err
		},
		"a resumed session": func(options *clients.CursorOptions) error {
			_, err := NewCursorClient().ContinueSession(context.Background(), "session-1", "and the signup test", options)
			return err
		},
	}
	for name, run := range runs {
		for _, tc := range []struct {
			name    string
			options *clients.CursorOptions
			want    string
		}{
			{name: "with the job's folder", options: &clients.CursorOptions{WorkDir: jobFolder}, want: jobFolder},
			{name: "with no folder, where nairid was started as before", options: &clients.CursorOptions{}, want: nairidFolder},
			{name: "with no options, where nairid was started as before", options: nil, want: nairidFolder},
		} {
			t.Run(name+" "+tc.name, func(t *testing.T) {
				bin := t.TempDir()
				record := filepath.Join(t.TempDir(), "record")
				script := "#!/bin/sh\npwd -P > '" + record + "'\n"
				if err := os.WriteFile(filepath.Join(bin, "cursor-agent"), []byte(script), 0o755); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
				t.Setenv("AGENT_EXEC_USER", "")

				if err := run(tc.options); err != nil {
					t.Fatal(err)
				}

				ranIn, err := os.ReadFile(record)
				if err != nil {
					t.Fatal(err)
				}
				want, err := filepath.EvalSymlinks(tc.want)
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.TrimSpace(string(ranIn)); got != want {
					t.Errorf("cursor-agent ran in %s, want %s", got, want)
				}
			})
		}
	}
}
