package env

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDefaultConfigDir(t *testing.T) {
	folder := func(t *testing.T, path string) {
		t.Helper()
		if err := os.MkdirAll(path, 0755); err != nil {
			t.Fatal(err)
		}
	}
	link := func(t *testing.T, target, path string) {
		t.Helper()
		folder(t, filepath.Dir(path))
		if err := os.Symlink(target, path); err != nil {
			t.Skipf("links are not available here: %v", err)
		}
	}

	tests := []struct {
		name  string
		setUp func(t *testing.T, current, legacy string)
		want  string
	}{
		{"fresh install", func(*testing.T, string, string) {}, "nairid"},
		{"old folder only", func(t *testing.T, _, legacy string) { folder(t, legacy) }, "eksecd"},
		{"new folder only", func(t *testing.T, current, _ string) { folder(t, current) }, "nairid"},
		{"a leftover of 0.0.90 beside the old folder", func(t *testing.T, current, legacy string) {
			folder(t, current)
			folder(t, legacy)
		}, "eksecd"},
		{"moved", func(t *testing.T, current, legacy string) {
			folder(t, current)
			link(t, "nairid", legacy)
		}, "nairid"},
		{"moved, and the folder was deleted since", func(t *testing.T, _, legacy string) { link(t, "nairid", legacy) }, "nairid"},
		{"a move that stopped before the swap", func(t *testing.T, current, legacy string) {
			folder(t, legacy)
			link(t, "nairid", current)
		}, "eksecd"},
		{"the new name links to the old folder", func(t *testing.T, current, legacy string) {
			folder(t, legacy)
			link(t, "eksecd", current)
		}, "eksecd"},
		{"the old name links to the user's own place", func(t *testing.T, current, legacy string) {
			own := filepath.Join(t.TempDir(), "volume")
			folder(t, own)
			folder(t, current)
			link(t, own, legacy)
		}, "eksecd"},
		{"the user's own place is not mounted", func(t *testing.T, current, legacy string) {
			folder(t, current)
			link(t, filepath.Join(t.TempDir(), "gone"), legacy)
		}, "eksecd"},
		{"the new name is a file", func(t *testing.T, current, _ string) {
			folder(t, filepath.Dir(current))
			if err := os.WriteFile(current, nil, 0644); err != nil {
				t.Fatal(err)
			}
		}, "eksecd"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			config := filepath.Join(home, ".config")
			tt.setUp(t, filepath.Join(config, "nairid"), filepath.Join(config, "eksecd"))

			got, err := DefaultConfigDir()
			if err != nil {
				t.Fatal(err)
			}
			if want := filepath.Join(config, tt.want); got != want {
				t.Errorf("got %s, want %s", got, want)
			}
		})
	}
}

func TestInDefaultConfigDir(t *testing.T) {
	for _, inUse := range []string{"eksecd", "nairid"} {
		t.Run(inUse, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			config := filepath.Join(home, ".config")
			if err := os.MkdirAll(filepath.Join(config, inUse), 0755); err != nil {
				t.Fatal(err)
			}
			tests := map[string]string{
				filepath.Join(config, "eksecd", "mcp", "servers.json"): filepath.Join(config, inUse, "mcp", "servers.json"),
				filepath.Join(config, "nairid", "mcp", "servers.json"): filepath.Join(config, inUse, "mcp", "servers.json"),
				filepath.Join(config, "nairid"):                        filepath.Join(config, inUse),
				filepath.Join(config, "nairid-notes", "a.md"):          filepath.Join(config, "nairid-notes", "a.md"),
				filepath.Join(home, "notes", "eksecd", "a.md"):         filepath.Join(home, "notes", "eksecd", "a.md"),
				config + "/eksecd/../opencode/opencode.json":           config + "/eksecd/../opencode/opencode.json",
				"notes/a.md": "notes/a.md",
			}
			for path, want := range tests {
				got, err := InDefaultConfigDir(path)
				if err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Errorf("InDefaultConfigDir(%s) = %s, want %s", path, got, want)
				}
			}
		})
	}
}

func TestAllConfigDirsHasBothDefaultFolders(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	eksecd, nairid := filepath.Join(home, ".config", "eksecd"), filepath.Join(home, ".config", "nairid")
	for configDir, want := range map[string][]string{
		eksecd:       {eksecd, nairid},
		nairid:       {nairid, eksecd},
		"/elsewhere": {"/elsewhere", nairid, eksecd},
	} {
		got, err := AllConfigDirs(configDir)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("AllConfigDirs(%s) = %v, %v, want %v", configDir, got, err, want)
		}
	}
}
