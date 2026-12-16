package utils

import (
	"os"
	"path/filepath"
	"testing"
)

const testArtifactsKey = "nairid=0.0.0 backend=http://127.0.0.1 agent=ag_123 key=0000 gateway=true stdio_only=true"

// downloadTestArtifacts writes a rule and an MCP config the way a full download does and records it.
func downloadTestArtifacts(t *testing.T) (rule, mcp string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", "")
	rule = filepath.Join(home, ".config", "eksecd", "rules", "style.md")
	mcp = filepath.Join(home, ".config", "eksecd", "mcp", "servers.json")
	writeTestFile(t, rule, "Use tabs.\n")
	writeTestFile(t, mcp, `{"mcpServers":{}}`)
	locations := []string{"~/.config/eksecd/rules/style.md", "~/.config/eksecd/mcp/servers.json"}
	if err := RememberArtifactsETag(testArtifactsKey, `"etag_1"`, locations); err != nil {
		t.Fatal(err)
	}
	return rule, mcp
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestArtifactsETag_IsSentOnlyWhileTheDownloadedFilesAreAsTheyWere(t *testing.T) {
	tests := []struct {
		name     string
		change   func(t *testing.T, rule, mcp string)
		key      string
		wantETag string
	}{
		{name: "files as downloaded", change: func(*testing.T, string, string) {}, wantETag: `"etag_1"`},
		{name: "another key", change: func(*testing.T, string, string) {}, key: testArtifactsKey + " other"},
		{
			name:   "a file removed",
			change: func(t *testing.T, rule, _ string) { removeTestFile(t, rule) },
		},
		{
			name:   "a file edited after the download",
			change: func(t *testing.T, _, mcp string) { writeTestFile(t, mcp, `{"mcpServers":{"fs":{}}}`) },
		},
		{
			name: "a file nairid did not download",
			change: func(t *testing.T, rule, _ string) {
				writeTestFile(t, filepath.Join(filepath.Dir(rule), "extra.md"), "Extra.\n")
			},
		},
		{
			name: "an artifact folder removed",
			change: func(t *testing.T, _, mcp string) {
				if err := os.RemoveAll(filepath.Dir(mcp)); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "the record forgotten",
			change: func(t *testing.T, _, _ string) {
				if err := ForgetArtifactsETag(); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rule, mcp := downloadTestArtifacts(t)
			tt.change(t, rule, mcp)

			key := testArtifactsKey
			if tt.key != "" {
				key = tt.key
			}
			if got := ArtifactsETag(key); got != tt.wantETag {
				t.Errorf("ArtifactsETag() = %q, want %q", got, tt.wantETag)
			}
		})
	}
}

func TestArtifactsETag_NoArtifactsRecordedNeedsEmptyFolders(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", "")
	if err := RememberArtifactsETag(testArtifactsKey, `"etag_empty"`, nil); err != nil {
		t.Fatal(err)
	}
	if got := ArtifactsETag(testArtifactsKey); got != `"etag_empty"` {
		t.Fatalf("ArtifactsETag() = %q with no artifact folders, want the recorded ETag", got)
	}

	writeTestFile(t, filepath.Join(home, ".config", "eksecd", "skills", "left-over.zip"), "zip")
	if got := ArtifactsETag(testArtifactsKey); got != "" {
		t.Errorf("ArtifactsETag() = %q with a skill nairid did not download, want none", got)
	}
}

func TestForgetArtifactsETag_WithoutARecordIsFine(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", "")
	if err := ForgetArtifactsETag(); err != nil {
		t.Fatal(err)
	}
}

func removeTestFile(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}
