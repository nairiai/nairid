package env

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	configDirName       = "nairid"
	legacyConfigDirName = "eksecd"
)

// DefaultConfigDir is nairid's folder in the user's ~/.config, whatever NAIRI_CONFIG_DIR says. It creates nothing.
//
// It is ~/.config/eksecd, as always. A later release moves that folder to ~/.config/nairid and leaves a link
// behind; this release only finds the data there after a rollback. A real eksecd folder wins over a nairid one,
// because nairid 0.0.90 wrote to ~/.config/nairid for a day and may have left an old copy there.
func DefaultConfigDir() (string, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}
	current := filepath.Join(homeDir, ".config", configDirName)
	legacy := filepath.Join(homeDir, ".config", legacyConfigDirName)

	currentInfo, err := os.Stat(current)
	if err != nil || !currentInfo.IsDir() {
		return legacy, nil
	}
	// Lstat, so a link to a folder that is not mounted right now still counts as there.
	legacyEntry, err := os.Lstat(legacy)
	if errors.Is(err, fs.ErrNotExist) {
		return current, nil
	}
	if err != nil || legacyEntry.Mode().Type() != fs.ModeSymlink {
		return legacy, nil
	}
	if target, err := os.Stat(legacy); err == nil && os.SameFile(target, currentInfo) {
		return current, nil
	}
	return legacy, nil
}

// AllConfigDirs is configDir and both folders in ~/.config that may hold nairid's older data. They may not exist.
func AllConfigDirs(configDir string) ([]string, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return []string{configDir}, fmt.Errorf("failed to get home directory: %w", err)
	}
	dirs := []string{configDir}
	for _, name := range []string{configDirName, legacyConfigDirName} {
		if dir := filepath.Join(homeDir, ".config", name); dir != configDir {
			dirs = append(dirs, dir)
		}
	}
	return dirs, nil
}

// InDefaultConfigDir turns a path in ~/.config/eksecd or ~/.config/nairid into the same path in DefaultConfigDir.
// The backend and older records may use either name. Any other path comes back as it is.
func InDefaultConfigDir(path string) (string, error) {
	configDir, err := DefaultConfigDir()
	if err != nil {
		return "", err
	}
	for _, name := range []string{configDirName, legacyConfigDirName} {
		rest, err := filepath.Rel(filepath.Join(filepath.Dir(configDir), name), path)
		if err == nil && filepath.IsLocal(rest) {
			return filepath.Join(configDir, rest), nil
		}
	}
	return path, nil
}
