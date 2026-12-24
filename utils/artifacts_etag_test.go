package utils

import (
	"os"
	"path/filepath"
	"testing"
)

const (
	testVersion = "0.0.0"
	testSetup   = "backend=http://127.0.0.1 agent=ag_123 key=0000 gateway=true stdio_only=true"
)

var testLocations = []string{"~/.config/eksecd/rules/style.md", "~/.config/eksecd/mcp/servers.json"}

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
	if err := RememberArtifactsETag(testVersion, testSetup, `"etag_1"`, testLocations); err != nil {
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

// The ETag goes out only from the nairid version that made the download. The files are kept after a
// failed download whatever the version, as a rollout restarts every agent.
func TestArtifactsETag_IsSentOnlyWhileTheDownloadedFilesAreAsTheyWere(t *testing.T) {
	unchanged := func(*testing.T, string, string) {}
	tests := []struct {
		name     string
		change   func(t *testing.T, rule, mcp string)
		version  string
		setup    string
		wantETag string
		wantKept bool
	}{
		{name: "files as downloaded", change: unchanged, wantETag: `"etag_1"`, wantKept: true},
		{name: "another nairid version", change: unchanged, version: "0.0.1", wantKept: true},
		{name: "another agent or MCP setup", change: unchanged, setup: testSetup + " other"},
		{
			name: "a backend without ETags", wantKept: true,
			change: func(t *testing.T, _, _ string) {
				if err := RememberArtifactsETag(testVersion, testSetup, "", testLocations); err != nil {
					t.Fatal(err)
				}
			},
		},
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
				path, err := ArtifactsETagPath()
				if err != nil {
					t.Fatal(err)
				}
				removeTestFile(t, path)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rule, mcp := downloadTestArtifacts(t)
			tt.change(t, rule, mcp)

			version, setup := testVersion, testSetup
			if tt.version != "" {
				version = tt.version
			}
			if tt.setup != "" {
				setup = tt.setup
			}
			if got := ArtifactsETag(version, setup); got != tt.wantETag {
				t.Errorf("ArtifactsETag() = %q, want %q", got, tt.wantETag)
			}
			if err := KeptArtifacts(setup); (err == nil) != tt.wantKept {
				t.Errorf("KeptArtifacts() = %v, want kept %v", err, tt.wantKept)
			}
		})
	}
}

// A record an earlier release wrote, in the same format, is a copy to keep.
func TestKeptArtifacts_ReadsAnEarlierReleasesRecord(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", "")
	writeTestFile(t, filepath.Join(home, ".config", "eksecd", "artifacts-etag.json"),
		`{"key":"nairid=0.0.148 `+testSetup+`","etag":"\"etag_1\"","files":[]}`)

	if err := KeptArtifacts(testSetup); err != nil {
		t.Errorf("KeptArtifacts() = %v, want the earlier release's download kept", err)
	}
	otherAgent := "backend=http://127.0.0.1 agent=ag_456 key=0000 gateway=true stdio_only=true"
	if err := KeptArtifacts(otherAgent); err == nil {
		t.Error("KeptArtifacts() kept another agent's download")
	}
}

// The record holds full paths, so it must still match after the folder changed its name, either way.
func TestKeptArtifacts_AfterTheConfigFolderWasRenamed(t *testing.T) {
	rule, _ := downloadTestArtifacts(t)
	eksecd := filepath.Dir(filepath.Dir(rule))
	nairid := filepath.Join(filepath.Dir(eksecd), "nairid")
	if err := os.Rename(eksecd, nairid); err != nil {
		t.Fatal(err)
	}
	if err := KeptArtifacts(testSetup); err != nil {
		t.Errorf("moved to nairid: %v", err)
	}

	if err := RememberArtifactsETag(testVersion, testSetup, `"etag_1"`, testLocations); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(nairid, eksecd); err != nil {
		t.Fatal(err)
	}
	if err := KeptArtifacts(testSetup); err != nil {
		t.Errorf("moved back to eksecd: %v", err)
	}
}

func TestArtifactsETag_NoArtifactsRecordedNeedsEmptyFolders(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", "")
	if err := RememberArtifactsETag(testVersion, testSetup, `"etag_empty"`, nil); err != nil {
		t.Fatal(err)
	}
	if got := ArtifactsETag(testVersion, testSetup); got != `"etag_empty"` {
		t.Fatalf("ArtifactsETag() = %q with no artifact folders, want the recorded ETag", got)
	}

	writeTestFile(t, filepath.Join(home, ".config", "eksecd", "skills", "left-over.zip"), "zip")
	if got := ArtifactsETag(testVersion, testSetup); got != "" {
		t.Errorf("ArtifactsETag() = %q with a skill nairid did not download, want none", got)
	}
}

func removeTestFile(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}
