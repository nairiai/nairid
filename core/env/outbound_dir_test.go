package env

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGetOutboundAttachmentsDir_OnlyAPlainJobIDGetsAFolder(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	if err := os.Chmod(configDir, 0700); err != nil {
		t.Fatal(err)
	}

	for _, jobID := range []string{"", ".", "..", "../escaped", "nested/job_1", `nested\job_1`, filepath.Join(configDir, "abs")} {
		if dir, err := GetOutboundAttachmentsDir(jobID); err == nil || dir != "" {
			t.Errorf("job ID %q got folder %q, err %v", jobID, dir, err)
		}
	}
	if entries, err := os.ReadDir(configDir); err != nil || len(entries) != 0 {
		t.Errorf("refused job IDs made %v in the config folder (err %v)", entries, err)
	}
	if info, err := os.Stat(configDir); err != nil || info.Mode().Perm() != 0700 {
		t.Errorf("refused job IDs changed the config folder: %v, %v", info, err)
	}

	for _, jobID := range []string{"j_01JF7Q3Z8X9Y2K4M6N8P0R2T4V", "job_01JF7Q3Z8X9Y2K4M6N8P0R2T4V", "job-123"} {
		dir, err := GetOutboundAttachmentsDir(jobID)
		if want := filepath.Join(configDir, "attachments", jobID); err != nil || dir != want {
			t.Errorf("job ID %q got %q, %v; want %q", jobID, dir, err, want)
		}
	}
}
