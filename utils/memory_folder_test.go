package utils

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"nairid/internal/testsupport"
)

func TestChangeMemoryFolder_NeverLeavesIt(t *testing.T) {
	for _, managed := range []bool{false, true} {
		t.Run(map[bool]string{false: "self-hosted", true: "managed"}[managed], func(t *testing.T) {
			homes := t.TempDir()
			t.Setenv("AGENT_EXEC_USER", "")
			if managed {
				testsupport.InstallFakeAgentUser(t)
				t.Cleanup(SetAgentHomesDirForTest(homes))
				t.Setenv("AGENT_EXEC_USER", "agent")
			}
			dir := filepath.Join(homes, "agent", ".nairi", "memory")
			outside := t.TempDir()
			private := filepath.Join(outside, "a.md")
			must(t, os.WriteFile(private, []byte("private"), 0o644))
			must(t, os.MkdirAll(filepath.Join(dir, "folder.md"), 0o755))
			must(t, os.WriteFile(filepath.Join(dir, "folder.md", "x"), nil, 0o644))
			for _, link := range []string{"dir", "gone"} {
				must(t, os.Symlink(outside, filepath.Join(dir, link)))
			}
			must(t, os.Symlink(private, filepath.Join(dir, "a.md")))

			ctx := context.Background()
			err := ChangeMemoryFolder(ctx, dir, []string{"gone/a.md", "missing.md"}, map[string][]byte{
				"a.md": []byte("new"), "dir/a.md": []byte("new"), "folder.md": []byte("new"), "z.md": []byte("new"),
			})
			if err == nil {
				t.Error("no error for a file that a folder is in the way of")
			}
			if got := readOrEmpty(private); got != "private" {
				t.Errorf("a file outside now holds %q", got)
			}
			if info, err := os.Lstat(filepath.Join(dir, "dir")); err != nil || info.Mode().IsRegular() || info.IsDir() {
				t.Errorf("the link in the way of a folder is gone: %v", err)
			}
			for _, name := range []string{"a.md", "z.md"} {
				if info, err := os.Lstat(filepath.Join(dir, name)); err != nil || !info.Mode().IsRegular() {
					t.Errorf("%s was not written as a file: %v", name, err)
				}
			}
			if entries, _ := os.ReadDir(filepath.Dir(dir)); len(entries) != 1 {
				t.Errorf("left something beside the folder: %v", entries)
			}
			err = ChangeMemoryFolder(ctx, dir, nil, map[string][]byte{"../out.md": nil, "y.md": []byte("new")})
			if err == nil || readOrEmpty(filepath.Join(dir, "y.md")) != "new" {
				t.Errorf("one bad path kept the other file from being written: %v", err)
			}
			for _, name := range []string{"../a.md", "/a.md", ".", "a/../../b.md"} {
				if ChangeMemoryFolder(ctx, dir, nil, map[string][]byte{name: nil}) == nil ||
					ChangeMemoryFolder(ctx, dir, []string{name}, nil) == nil {
					t.Errorf("took the path %q", name)
				}
			}
		})
	}
}
