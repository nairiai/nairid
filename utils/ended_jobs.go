package utils

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"nairid/core/env"
)

// LatestChange is the newest modification time of path and everything below it. A folder's own time
// does not change when a file in it grows, so the files are read too.
func LatestChange(path string) (time.Time, error) {
	var latest time.Time
	err := filepath.WalkDir(path, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.ModTime().After(latest) {
			latest = info.ModTime()
		}
		return nil
	})
	return latest, err
}

// LatestChangeAsAgentUser is LatestChange read as the agent user for a path in its home, which nairid's
// own user may not be able to read in managed mode.
func LatestChangeAsAgentUser(path string) (time.Time, error) {
	execUser := os.Getenv("AGENT_EXEC_USER")
	if execUser == "" || !strings.HasPrefix(filepath.Clean(path), filepath.Join(agentHomesDir, execUser)+"/") {
		return LatestChange(path)
	}
	var stdout, stderr bytes.Buffer
	cmd := runAsUser(execUser, "find", path, "-exec", "stat", "-c", "%Y", "{}", "+")
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return time.Time{}, fmt.Errorf(
			"failed to read change times as user %s: %w (stderr: %s)", execUser, err, stderr.String(),
		)
	}
	return latestOf(stdout.String())
}

// latestOf is the newest of the stat %Y times, one per line in seconds since the epoch.
func latestOf(findTimes string) (time.Time, error) {
	var latest time.Time
	for _, line := range strings.Fields(findTimes) {
		seconds, err := strconv.ParseFloat(line, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("unexpected change time %q: %w", line, err)
		}
		changed := time.Unix(0, int64(seconds*float64(time.Second)))
		if changed.After(latest) {
			latest = changed
		}
	}
	if latest.IsZero() {
		return time.Time{}, errors.New("found no change times")
	}
	return latest, nil
}

// RemoveEndedJobAttachments removes the outbound attachment folder of each job that is not in activeJobIDs
// and has not changed since modifiedBefore. A turn clears its own files after the upload, so this removes
// the empty folders of ended jobs and the files of a turn whose upload failed.
func RemoveEndedJobAttachments(activeJobIDs map[string]bool, modifiedBefore time.Time) (int, error) {
	configDir, err := env.GetConfigDir()
	if err != nil {
		return 0, fmt.Errorf("failed to get config directory: %w", err)
	}
	attachmentsDir := filepath.Join(configDir, "attachments")
	entries, err := os.ReadDir(attachmentsDir)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("failed to list %s: %w", attachmentsDir, err)
	}
	root, err := os.OpenRoot(attachmentsDir)
	if err != nil {
		return 0, fmt.Errorf("failed to open %s: %w", attachmentsDir, err)
	}
	defer func() { _ = root.Close() }()

	removed := 0
	var failures []error
	for _, entry := range entries {
		jobID := entry.Name()
		if !entry.IsDir() || activeJobIDs[jobID] {
			continue
		}
		changed, err := LatestChange(filepath.Join(attachmentsDir, jobID))
		if err != nil {
			failures = append(failures, fmt.Errorf("failed to check attachments of job %s: %w", jobID, err))
			continue
		}
		if !changed.Before(modifiedBefore) {
			continue
		}
		if err := root.RemoveAll(jobID); err != nil {
			failures = append(failures, fmt.Errorf("failed to remove attachments of ended job %s: %w", jobID, err))
			continue
		}
		removed++
	}
	return removed, errors.Join(failures...)
}

// RemoveAllAsAgentUser removes path and everything below it, as the agent user when AGENT_EXEC_USER owns it.
func RemoveAllAsAgentUser(path string) error {
	return removeAllAsTargetUser(path)
}
