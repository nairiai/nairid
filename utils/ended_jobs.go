package utils

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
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

// The agent user owns the folders nairid checks and removes as that user, and can stop or flood those
// commands, so nairid waits and keeps only this much. agentUserCommandTimeout is a variable so tests can
// shorten it.
var agentUserCommandTimeout = time.Minute

const (
	keptChangeTimesBytes = 1 << 20
	keptFolderNamesBytes = 1 << 20
	keptStderrBytes      = 4 << 10
)

// LatestChangeAsAgentUser is LatestChange read as the agent user for a path in its home, which nairid's
// own user may not be able to read in managed mode.
func LatestChangeAsAgentUser(path string) (time.Time, error) {
	execUser, inAgentHome := agentUserOwning(path)
	if !inAgentHome {
		return LatestChange(path)
	}
	changeTimes := &firstBytes{limit: keptChangeTimesBytes}
	stderr := &firstBytes{limit: keptStderrBytes}
	cmd := runAsUser(execUser, "find", path, "-exec", "stat", "-c", "%Y", "{}", "+")
	cmd.Stdout = changeTimes
	cmd.Stderr = stderr
	if err := runWithTimeout(cmd, agentUserCommandTimeout); err != nil {
		return time.Time{}, fmt.Errorf(
			"failed to read change times as user %s: %w (stderr: %s)", execUser, err, stderr.kept.String(),
		)
	}
	if changeTimes.dropped {
		return time.Time{}, fmt.Errorf("%s holds more files than nairid checks", path)
	}
	return latestOf(changeTimes.kept.String())
}

// firstBytes keeps the first limit bytes written to it and drops the rest.
type firstBytes struct {
	kept    bytes.Buffer
	limit   int
	dropped bool
}

func (f *firstBytes) Write(p []byte) (int, error) {
	room := f.limit - f.kept.Len()
	if len(p) > room {
		f.dropped = true
	}
	f.kept.Write(p[:min(room, len(p))])
	return len(p), nil
}

// runWithTimeout runs cmd and kills it after timeout. A child the kill leaves behind keeps the output
// pipes open, so WaitDelay closes them.
func runWithTimeout(cmd *exec.Cmd, timeout time.Duration) error {
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	var timedOut atomic.Bool
	timer := time.AfterFunc(timeout, func() {
		timedOut.Store(true)
		_ = cmd.Process.Kill()
	})
	defer timer.Stop()
	err := cmd.Wait()
	if timedOut.Load() {
		return fmt.Errorf("stopped after %s", timeout)
	}
	return err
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

// RemoveEndedJobAttachments removes the outbound attachment folder of each job that holdsJob does not know
// and that has not changed since modifiedBefore. A turn clears its own files after the upload, so this removes
// the empty folders of ended jobs and the files of a turn whose upload failed.
func RemoveEndedJobAttachments(holdsJob func(jobID string) bool, modifiedBefore time.Time) (int, error) {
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
		if !entry.IsDir() || holdsJob(jobID) {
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
		jobCameBackDuringThePass := holdsJob(jobID)
		if jobCameBackDuringThePass {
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

// FetchedFilesSession is the session of the files an agent asked for itself. They are apart from those of the job's
// messages, as they can go earlier: the agent can ask for them again.
func FetchedFilesSession(jobID string) string { return filepath.Join("job_"+jobID, fetchedFilesDir) }

const fetchedFilesDir = "fetched"

// RemoveOldReceivedFiles removes the files that jobs were sent: those an agent asked for itself once hasEnded says so
// and they have not changed since fetchedBefore, and the whole folder of a job that isKept does not know after
// forgottenBefore. Every nairid of this machine has its folders here, also those with another config folder, whose jobs
// nobody can ask for. So hasEnded must be true only for jobs of this config folder, and forgottenBefore far back.
func RemoveOldReceivedFiles(
	hasEnded, isKept func(jobID string) bool, fetchedBefore, forgottenBefore time.Time,
) (int, error) {
	dir := env.AttachmentsDir.Path()
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("failed to list %s: %w", dir, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, fmt.Errorf("failed to open %s: %w", dir, err)
	}
	defer func() { _ = root.Close() }()

	removed := 0
	var failures []error
	remove := func(name string, before time.Time, mayGo func() bool) {
		info, err := root.Lstat(name)
		if err != nil || !info.IsDir() {
			return
		}
		changed, err := LatestChange(filepath.Join(dir, name))
		if err == nil && (!changed.Before(before) || !mayGo()) {
			return
		}
		if err == nil {
			err = root.RemoveAll(name)
		}
		switch {
		case errors.Is(err, fs.ErrPermission): // of another user's nairid
		case err != nil:
			failures = append(failures, fmt.Errorf("failed to remove received files in %s: %w", name, err))
		default:
			removed++
		}
	}
	for _, entry := range entries {
		jobID, isJob := strings.CutPrefix(entry.Name(), "job_")
		if !isJob || !entry.IsDir() {
			continue
		}
		if hasEnded(jobID) {
			remove(filepath.Join(entry.Name(), fetchedFilesDir), fetchedBefore, func() bool { return hasEnded(jobID) })
		}
		if !isKept(jobID) {
			remove(entry.Name(), forgottenBefore, func() bool { return !isKept(jobID) })
		}
	}
	return removed, errors.Join(failures...)
}

// FolderNamesAsAgentUser is the names of the folders directly in dir. The agent user can close a folder in
// its home to nairid's own user, so a dir nairid may not open there is listed as the agent user.
func FolderNamesAsAgentUser(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	execUser, inAgentHome := agentUserOwning(dir)
	closedToNairid := inAgentHome && errors.Is(err, fs.ErrPermission)
	if !closedToNairid {
		var names []string
		for _, entry := range entries {
			if entry.IsDir() {
				names = append(names, entry.Name())
			}
		}
		return names, err
	}
	folders := &firstBytes{limit: keptFolderNamesBytes}
	stderr := &firstBytes{limit: keptStderrBytes}
	cmd := runAsUser(execUser, "find", dir, "-mindepth", "1", "-maxdepth", "1", "-type", "d", "-print0")
	cmd.Stdout = folders
	cmd.Stderr = stderr
	if err := runWithTimeout(cmd, agentUserCommandTimeout); err != nil {
		return nil, fmt.Errorf("failed to list %s as user %s: %w (stderr: %s)", dir, execUser, err, stderr.kept.String())
	}
	if folders.dropped {
		return nil, fmt.Errorf("%s holds more folders than nairid lists", dir)
	}
	var names []string
	for _, folder := range strings.Split(folders.kept.String(), "\x00") {
		if folder != "" {
			names = append(names, filepath.Base(folder))
		}
	}
	return names, nil
}

// RemoveAllAsAgentUser removes path and everything below it, as the agent user when AGENT_EXEC_USER owns it.
func RemoveAllAsAgentUser(path string) error {
	execUser, inAgentHome := agentUserOwning(path)
	if !inAgentHome {
		return os.RemoveAll(path)
	}
	stderr := &firstBytes{limit: keptStderrBytes}
	cmd := runAsUser(execUser, "rm", "-rf", path)
	cmd.Stderr = stderr
	if err := runWithTimeout(cmd, agentUserCommandTimeout); err != nil {
		return fmt.Errorf("failed to remove %s as user %s: %w (stderr: %s)", path, execUser, err, stderr.kept.String())
	}
	return nil
}

// agentUserOwning reports the managed-mode agent user when path is inside its home.
func agentUserOwning(path string) (execUser string, inAgentHome bool) {
	execUser = os.Getenv("AGENT_EXEC_USER")
	if execUser == "" {
		return "", false
	}
	return execUser, strings.HasPrefix(filepath.Clean(path), filepath.Join(agentHomesDir, execUser)+"/")
}
