package handlers

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A job laid out in a job folder gets the same outbound folder as a one-repo job: every turn starts in the job
// folder and is given the job's own folder for files sent to the user, outside the job folder, and nothing else.
func TestASecureModeJobFolderJobGetsItsOwnOutboundDirBesideItsJobFolder(t *testing.T) {
	f := newJobFolderFixture(t)
	configDir := t.TempDir()
	t.Setenv("NAIRI_CONFIG_DIR", configDir)
	f.handler.SetSecureMode(true)
	outboundAtStart := []bool{}
	f.agent.duringRun = func(string) {
		info, err := os.Stat(filepath.Join(configDir, "attachments", "j1"))
		outboundAtStart = append(outboundAtStart, err == nil && info.IsDir())
	}

	f.start(t, "j1", "cmsg_1")
	f.reply(t, "j1", "cmsg_2")

	realConfigDir, err := filepath.EvalSymlinks(configDir)
	if err != nil {
		t.Fatal(err)
	}
	outbound := filepath.Join(realConfigDir, "attachments", "j1")
	folder := f.folderOf("j1")
	f.agent.mu.Lock()
	workDirs, given := slices.Clone(f.agent.workDirs), slices.Clone(f.agent.outbound)
	f.agent.mu.Unlock()
	if want := []string{folder, folder}; !slices.Equal(workDirs, want) {
		t.Errorf("the turns started in %q, want the job folder %q", workDirs, want)
	}
	if want := []string{outbound, outbound}; !slices.Equal(given, want) {
		t.Errorf("the turns were given outbound folders %q, want the job's own %q", given, want)
	}
	if !slices.Equal(outboundAtStart, []bool{true, true}) {
		t.Errorf("the outbound folder was there when the turns ran: %v, want both", outboundAtStart)
	}
	for _, inside := range [][2]string{{outbound, folder}, {folder, outbound}} {
		if rel, err := filepath.Rel(inside[1], inside[0]); err == nil && !strings.HasPrefix(rel, "..") {
			t.Errorf("%s lies in %s", inside[0], inside[1])
		}
	}
}
