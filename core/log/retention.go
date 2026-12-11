package log

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// FilesVariable names the env var that turns nairid's log files off. Where stdout is already collected, such
// as a Kubernetes pod, the files only repeat it.
const FilesVariable = "NAIRI_LOG_FILES"

// FileRetentionDays is how long nairid keeps its log files when it writes them.
const FileRetentionDays = 7

// FilesEnabled reports whether nairid writes log files: true unless NAIRI_LOG_FILES is a false value
// ("false", "0", ...). An invalid value keeps the files.
func FilesEnabled() bool {
	raw := os.Getenv(FilesVariable)
	if raw == "" {
		return true
	}
	enabled, err := strconv.ParseBool(raw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: invalid %s=%q, writing log files\n", FilesVariable, raw)
		return true
	}
	return enabled
}

// RetentionCutoff is the modification time before which a log file has expired.
func RetentionCutoff(now time.Time, days int) time.Time {
	return now.AddDate(0, 0, -days)
}

// RemoveExpiredFiles deletes the files in dir named <prefix>*<suffix> last modified before cutoff, except
// keepPath (the file being written). It reports to stderr, not through the logger, because the logger may
// be the rotating writer that is calling it.
func RemoveExpiredFiles(dir, prefix, suffix, keepPath string, cutoff time.Time) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			fmt.Fprintf(os.Stderr, "Warning: failed to list %s for log retention: %v\n", dir, err)
		}
		return 0
	}

	removed := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
			continue
		}
		path := filepath.Join(dir, name)
		if path == keepPath {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		if err := os.Remove(path); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to remove expired log %s: %v\n", path, err)
			continue
		}
		removed++
	}
	return removed
}
