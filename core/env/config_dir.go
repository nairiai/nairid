package env

import (
	"fmt"
	"os"
	"path/filepath"
)

const (
	configDirName       = "nairid"
	legacyConfigDirName = "eksecd"
)

// DefaultConfigDir is nairid's folder in the user's ~/.config, whatever NAIRI_CONFIG_DIR says: ~/.config/nairid, or
// ~/.config/eksecd where MoveDefaultConfigDir could not move that. It creates nothing.
func DefaultConfigDir() (string, error) {
	dir, err := defaultConfigDir()
	if err != nil {
		return "", err
	}
	return dir.Path(), nil
}

func defaultConfigDir() (RenamedDir, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return RenamedDir{}, fmt.Errorf("failed to get home directory: %w", err)
	}
	return RenamedDir{
		Old: filepath.Join(homeDir, ".config", legacyConfigDirName),
		New: filepath.Join(homeDir, ".config", configDirName),
	}, nil
}

// MoveDefaultConfigDir moves ~/.config/eksecd to ~/.config/nairid, as RenamedDir.Move does. With a config folder of
// the user's own choice, by NAIRI_CONFIG_DIR, it moves nothing.
func MoveDefaultConfigDir(inUse func() error) error {
	if chosenConfigDir() != "" {
		return nil
	}
	dir, err := defaultConfigDir()
	if err != nil {
		return err
	}
	return dir.Move(inUse)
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
