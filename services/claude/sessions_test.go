package claude

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nairid/utils"
)

func makeAgedProject(t *testing.T, projectsDir, name string, age time.Duration) string {
	t.Helper()
	dir := filepath.Join(projectsDir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	modTime := time.Now().Add(-age)
	for _, path := range []string{file, dir} {
		if err := os.Chtimes(path, modTime, modTime); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

var localFiles = projectFolders{
	folderNames: utils.FolderNamesAsAgentUser, latestChange: utils.LatestChange, removeAll: os.RemoveAll,
}

// Claude's sessions of an ended job go, from a worktree or a job folder of an agent with two or more repos.
// The agent's memory, a held job, a session still being written, a
// job that started in the grace period and another agent's jobs stay. The folder names are the ones Claude
// made on a running agent.
func TestRemoveEndedProjectFoldersRemovesOnlyEndedJobSessions(t *testing.T) {
	projectsDir := t.TempDir()
	jobBases := []string{"/home/nairi/.eksec_worktrees/nairi-ops", "/home/nairi/.eksec_jobs/nairi-ops"}
	day := 24 * time.Hour
	ended := []string{
		makeAgedProject(t, projectsDir, "-home-nairi--eksec-worktrees-nairi-ops-j-01M8E13KPMK35ZKY1XQQYA00S6", 3*day),
		makeAgedProject(t, projectsDir, "-home-nairi--eksec-jobs-nairi-ops-j-01M8F0RQ0ZK2N6W1D9PH4X7T3B", 3*day),
	}
	stillWriting := makeAgedProject(t, projectsDir, "-home-nairi--eksec-worktrees-nairi-ops-j-01M93GJ1ESQ2VC8J71ZHZ15Q14", 3*day)
	if err := os.WriteFile(filepath.Join(stillWriting, "session.jsonl"), []byte("{}\n{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	kept := []string{
		stillWriting,
		makeAgedProject(t, projectsDir, "-home-nairi-repo", 3*day),
		makeAgedProject(t, projectsDir, "-home-nairi--eksec-worktrees-nairi-ops-j-01M8E5VC010C3R8W69DHXFPBA4", 3*day),
		makeAgedProject(t, projectsDir, "-home-nairi--eksec-worktrees-nairi-ops-j-01M8E7QTNNVA10XT5HGDZG3AQE", time.Minute),
		makeAgedProject(t, projectsDir, "-home-nairi--eksec-worktrees-nairi-ops-analyst-j-01M8E89CXHMAD4A9SQCFHV4Z0S", 3*day),
	}
	held := map[string]bool{"j_01M8E5VC010C3R8W69DHXFPBA4": true}

	removed, err := localFiles.removeEnded(projectsDir, jobBases, held, time.Now().Add(-2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if removed != len(ended) {
		t.Errorf("removed %d folders, want %d", removed, len(ended))
	}
	for _, dir := range ended {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("the ended job's sessions in %s were kept", filepath.Base(dir))
		}
	}
	for _, dir := range kept {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("%s was removed", filepath.Base(dir))
		}
	}
}

// A folder nairid can't read inside, as in managed mode before it read as the agent user, is reported
// instead of skipped without a word, and the other ended jobs are still cleaned.
func TestRemoveEndedProjectFoldersReportsAFolderItCannotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	projectsDir := t.TempDir()
	jobBases := []string{"/home/nairi/.eksec_worktrees/nairi-ops"}
	const worktreeJob = "-home-nairi--eksec-worktrees-nairi-ops-j-"
	day := 24 * time.Hour
	unreadable := makeAgedProject(t, projectsDir, worktreeJob+"01M8E13KPMK35ZKY1XQQYA00S6", 3*day)
	subagents := filepath.Join(unreadable, "subagents")
	if err := os.Mkdir(subagents, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(subagents, 0o755) })
	ended := makeAgedProject(t, projectsDir, worktreeJob+"01M93GJ1ESQ2VC8J71ZHZ15Q14", 3*day)

	removed, err := localFiles.removeEnded(projectsDir, jobBases, nil, time.Now().Add(-2*time.Hour))
	if err == nil || !strings.Contains(err.Error(), filepath.Base(unreadable)) {
		t.Errorf("error %v does not name the folder it could not read", err)
	}
	if removed != 1 {
		t.Errorf("removed %d folders, want 1", removed)
	}
	if _, err := os.Stat(ended); !os.IsNotExist(err) {
		t.Error("the readable ended job's sessions were kept")
	}
}

// The backend gives dashboard chats, scheduled jobs and API jobs IDs that start with job_, and Slack jobs IDs
// that start with j_. Ended jobs of both kinds are cleaned, and a held job of either kind stays. The folder
// names are the ones Claude made on a running agent.
func TestRemoveEndedProjectFoldersKnowsBothKindsOfJobID(t *testing.T) {
	projectsDir := t.TempDir()
	jobBases := []string{"/home/agentrunner/.eksec_worktrees/hosted-claude", "/home/agentrunner/.eksec_jobs/hosted-claude"}
	day := 24 * time.Hour
	ended := []string{
		makeAgedProject(t, projectsDir, "-home-agentrunner--eksec-worktrees-hosted-claude-job-01M8V8TG4VBT8G10NET68G2ANJ", 3*day),
		makeAgedProject(t, projectsDir, "-home-agentrunner--eksec-jobs-hosted-claude-job-01M8W2CVEGYDWK5MN81V1WXVJ5", 3*day),
		makeAgedProject(t, projectsDir, "-home-agentrunner--eksec-worktrees-hosted-claude-j-01M8V8CJ2SATW1CHJRGQGFMXJH", 3*day),
	}
	kept := []string{
		makeAgedProject(t, projectsDir, "-home-agentrunner--eksec-worktrees-hosted-claude-job-01M9J7A842JJ4N0AQ6D6DRRPMF", 3*day),
		makeAgedProject(t, projectsDir, "-home-agentrunner--eksec-worktrees-hosted-claude-j-01M9J7AGC77J30QD2VH2YS4SSE", 3*day),
		makeAgedProject(t, projectsDir, "-home-agentrunner--eksec-worktrees-hosted-claude-job-01M9J7HBA3S3DZNFYGSYC1VKV4", time.Minute),
		makeAgedProject(t, projectsDir, "-home-agentrunner--eksec-worktrees-hosted-claude-jobs-01M8V8TG4VBT8G10NET68G2ANJ", 3*day),
		makeAgedProject(t, projectsDir, "-home-agentrunner--eksec-worktrees-hosted-claude-job-01M8V8TG4VBT8G10NET68G2ANJ-notes", 3*day),
		makeAgedProject(t, projectsDir, "-home-agentrunner--eksec-worktrees-hosted-claude-job-j-01M8V8TG4VBT8G10NET68G2ANJ", 3*day),
	}
	held := map[string]bool{"job_01M9J7A842JJ4N0AQ6D6DRRPMF": true, "j_01M9J7AGC77J30QD2VH2YS4SSE": true}

	removed, err := localFiles.removeEnded(projectsDir, jobBases, held, time.Now().Add(-2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if removed != len(ended) {
		t.Errorf("removed %d folders, want %d", removed, len(ended))
	}
	for _, dir := range ended {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("the ended job's sessions in %s were kept", filepath.Base(dir))
		}
	}
	for _, dir := range kept {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("%s was removed", filepath.Base(dir))
		}
	}
}

// In managed mode the agent user can close its Claude projects folder to nairid's own user. The clean-up
// asks for the folder names instead of opening the folder itself.
func TestRemoveEndedProjectFoldersCleansAProjectsFolderItCannotOpenItself(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens every folder")
	}
	projectsDir := t.TempDir()
	jobBases := []string{"/home/agentrunner/.eksec_worktrees/api"}
	const ended = "-home-agentrunner--eksec-worktrees-api-j-01M93GJ1ESQ2VC8J71ZHZ15Q14"
	endedPath := makeAgedProject(t, projectsDir, ended, 3*24*time.Hour)
	const searchAndWriteButNoListing = 0o300
	if err := os.Chmod(projectsDir, searchAndWriteButNoListing); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(projectsDir, 0o755) })
	listedForNairid := projectFolders{
		folderNames:  func(string) ([]string, error) { return []string{ended, "memory"}, nil },
		latestChange: utils.LatestChange,
		removeAll:    func(path string) error { return exec.Command("rm", "-rf", path).Run() },
	}

	removed, err := listedForNairid.removeEnded(projectsDir, jobBases, nil, time.Now().Add(-2*time.Hour))

	if err != nil || removed != 1 {
		t.Errorf("removed %d folders, %v; want the one ended job's sessions removed", removed, err)
	}
	if _, err := os.Stat(endedPath); !os.IsNotExist(err) {
		t.Errorf("the ended job's sessions stayed: %v", err)
	}
}

func TestRemoveEndedProjectFoldersHasNothingToDoWithoutAProjectsFolder(t *testing.T) {
	neverMade := filepath.Join(t.TempDir(), "projects")

	removed, err := localFiles.removeEnded(neverMade, []string{"/home/nairi/.eksec_worktrees/api"}, nil, time.Now())

	if removed != 0 || err != nil {
		t.Errorf("removed %d folders, %v; want nothing removed and no error", removed, err)
	}
}
