package utils

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

// DirLock represents a directory-based lock using the current working directory
type DirLock struct {
	lockFile *flock.Flock
	lockPath string
}

// sanitizeDirPath converts a directory path to a safe filename
// Replaces special characters that could cause filesystem issues
func sanitizeDirPath(dirPath string) string {
	// Replace forward and back slashes with --
	sanitized := strings.ReplaceAll(dirPath, "/", "--")
	sanitized = strings.ReplaceAll(sanitized, "\\", "--")

	// Replace other problematic characters with safe alternatives
	sanitized = strings.ReplaceAll(sanitized, ":", "--")
	sanitized = strings.ReplaceAll(sanitized, "*", "-star-")
	sanitized = strings.ReplaceAll(sanitized, "?", "-q-")
	sanitized = strings.ReplaceAll(sanitized, "\"", "-quote-")
	sanitized = strings.ReplaceAll(sanitized, "<", "-lt-")
	sanitized = strings.ReplaceAll(sanitized, ">", "-gt-")
	sanitized = strings.ReplaceAll(sanitized, "|", "-pipe-")

	// Remove any remaining problematic characters using regex
	reg := regexp.MustCompile(`[^\w\-.]`)
	sanitized = reg.ReplaceAllString(sanitized, "-")

	// Remove leading/trailing dots and dashes to avoid hidden files
	sanitized = strings.Trim(sanitized, ".-")

	// Ensure we have a non-empty filename
	if sanitized == "" {
		sanitized = "default"
	}

	return sanitized
}

// NewDirLock creates a new directory lock for the specified path.
// If path is empty, it uses the current working directory.
func NewDirLock(path string) (*DirLock, error) {
	lockDir := path

	// If no path provided, use current working directory
	if lockDir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("failed to get current working directory: %w", err)
		}
		lockDir = cwd
	}

	// Sanitize the directory path to create a safe filename
	sanitizedDir := sanitizeDirPath(lockDir)

	// Get system temp directory
	tempDir := os.TempDir()

	// The old name stays: the lock keeps out other versions of nairid only when all of them take the same file.
	eksecdTempDir := filepath.Join(tempDir, "eksecd")
	if err := os.MkdirAll(eksecdTempDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create eksecd temp directory: %w", err)
	}

	// Create lock file path using sanitized directory name
	lockFileName := fmt.Sprintf("%s.lock", sanitizedDir)
	lockPath := filepath.Join(eksecdTempDir, lockFileName)

	// Create flock instance
	lockFile := flock.New(lockPath)

	return &DirLock{
		lockFile: lockFile,
		lockPath: lockPath,
	}, nil
}

// ErrDirLocked means another process holds the lock of the directory.
var ErrDirLocked = errors.New("another nairid instance is already running in this path")

// TryLock attempts to acquire the directory lock
// Returns nil if successful, error if lock is already held or other error occurs
func (dl *DirLock) TryLock() error {
	locked, err := dl.lockFile.TryLock()
	if err == nil && !locked {
		// Another nairid may be in OtherInstanceRunning, which holds each lock for a moment.
		time.Sleep(100 * time.Millisecond)
		locked, err = dl.lockFile.TryLock()
	}
	if err != nil {
		return fmt.Errorf("failed to try lock: %w", err)
	}

	if !locked {
		return ErrDirLocked
	}

	return nil
}

// Unlock releases the directory lock and removes the lock file
func (dl *DirLock) Unlock() error {
	if dl.lockFile == nil {
		return nil
	}

	// Unlock the file
	err := dl.lockFile.Unlock()
	if err != nil {
		return fmt.Errorf("failed to unlock: %w", err)
	}

	// Remove the lock file
	if err := os.Remove(dl.lockPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove lock file: %w", err)
	}

	return nil
}

// GetLockPath returns the path to the lock file (for debugging/testing)
func (dl *DirLock) GetLockPath() string {
	return dl.lockPath
}

// OtherInstanceRunning gives an error when another nairid with the same temp folder may be running, in any folder:
// when some lock other than dl is held, or can't be checked.
func (dl *DirLock) OtherInstanceRunning() error {
	dir := filepath.Dir(dl.lockPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("failed to look for other nairid instances: %w", err)
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if path == dl.lockPath || filepath.Ext(path) != ".lock" {
			continue
		}
		lock := flock.New(path, flock.SetFlag(os.O_RDONLY))
		free, err := lock.TryRLock()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("failed to check for another nairid instance: %w", err)
		}
		if !free {
			return fmt.Errorf("another nairid is running, which holds %s", path)
		}
		if err := lock.Unlock(); err != nil {
			return fmt.Errorf("failed to let go of %s: %w", path, err)
		}
	}
	return nil
}
