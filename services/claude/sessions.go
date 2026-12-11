package claude

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"nairid/clients"
	"nairid/utils"
)

// jobFolderName matches the end of a Claude project folder made for a job's worktree: Claude names the folder
// after the working directory with every character but a letter or digit made "-", so j_<ULID> ends as j-<ULID>
// and job_<ULID> as job-<ULID>. The backend gives job IDs of both kinds.
var jobFolderName = regexp.MustCompile(`^(j|job)-([0-9A-Z]{26})$`)

// RemoveEndedSessions removes the Claude project folders (transcripts and subagent files) of ended jobs.
// Only folders named for a job folder directly under one of jobBases are touched, so the agent's memory
// and the projects of the repository itself stay.
func (c *ClaudeService) RemoveEndedSessions(
	jobBases []string, activeJobIDs map[string]bool, modifiedBefore time.Time,
) (int, error) {
	projectsDir, err := claudeProjectsDir()
	if err != nil {
		return 0, err
	}
	agentFiles := projectFolders{
		folderNames:  utils.FolderNamesAsAgentUser,
		latestChange: utils.LatestChangeAsAgentUser,
		removeAll:    utils.RemoveAllAsAgentUser,
	}
	return agentFiles.removeEnded(projectsDir, jobBases, activeJobIDs, modifiedBefore)
}

func claudeProjectsDir() (string, error) {
	if configDir := os.Getenv("CLAUDE_CONFIG_DIR"); configDir != "" {
		return filepath.Join(configDir, "projects"), nil
	}
	if execUser := clients.AgentExecUser(); execUser != "" {
		return filepath.Join("/home", execUser, ".claude", "projects"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}
	return filepath.Join(home, ".claude", "projects"), nil
}

// projectFolders lists, reads and removes Claude project folders. In managed mode the agent user owns them
// and nairid's own user can't read inside, so they are read and removed as the agent user, and listed as
// the agent user when nairid's own user may not open the folder that holds them.
type projectFolders struct {
	folderNames  func(dir string) ([]string, error)
	latestChange func(path string) (time.Time, error)
	removeAll    func(path string) error
}

// removeEnded removes the project folders of ended jobs. A folder it can't check or remove is reported in
// the error, and the others are still done.
func (p projectFolders) removeEnded(
	projectsDir string, jobBases []string, activeJobIDs map[string]bool, modifiedBefore time.Time,
) (int, error) {
	folders, err := p.folderNames(projectsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("failed to list %s: %w", projectsDir, err)
	}

	removed := 0
	var failures []error
	for _, folder := range folders {
		jobID, isJobFolder := endedJobOf(folder, jobBases)
		if !isJobFolder || activeJobIDs[jobID] {
			continue
		}
		path := filepath.Join(projectsDir, folder)
		changed, err := p.latestChange(path)
		if err != nil {
			failures = append(failures, fmt.Errorf("failed to check Claude sessions of %s: %w", folder, err))
			continue
		}
		if !changed.Before(modifiedBefore) {
			continue
		}
		if err := p.removeAll(path); err != nil {
			failures = append(failures, fmt.Errorf("failed to remove Claude sessions of %s: %w", folder, err))
			continue
		}
		removed++
	}
	return removed, errors.Join(failures...)
}

// endedJobOf is the job ID of a project folder Claude made for a job folder directly under one of jobBases.
func endedJobOf(folder string, jobBases []string) (string, bool) {
	for _, base := range jobBases {
		folderJob, underBase := strings.CutPrefix(folder, claudeProjectName(base)+"-")
		if !underBase {
			continue
		}
		if idParts := jobFolderName.FindStringSubmatch(folderJob); idParts != nil {
			return idParts[1] + "_" + idParts[2], true
		}
	}
	return "", false
}

// claudeProjectName is the folder name Claude gives the project of a working directory.
func claudeProjectName(dir string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, dir)
}
