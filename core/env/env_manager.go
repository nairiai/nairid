package env

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"nairid/core/log"
	"github.com/joho/godotenv"
)

type EnvManager struct {
	mu       sync.RWMutex
	envVars  map[string]string
	envPath  string
	ticker   *time.Ticker
	stopChan chan struct{}
	hooks    []func()

	// Keys the backend set, each with the value it hid, so a key removed on the backend
	// gets its local value back instead of lingering.
	backendKeys map[string]priorValue
}

type priorValue struct {
	value string
	set   bool
}

func NewEnvManager() (*EnvManager, error) {
	configDir, err := GetConfigDir()
	if err != nil {
		return nil, fmt.Errorf("failed to get config directory: %w", err)
	}

	envPath := filepath.Join(configDir, ".env")

	em := &EnvManager{
		envVars:  make(map[string]string),
		envPath:  envPath,
		stopChan: make(chan struct{}),
		hooks:    []func(){},
	}

	if err := em.Load(); err != nil {
		log.Error("Failed to load initial environment variables: %v", err)
	}

	return em, nil
}

// GetConfigDir returns the config directory path, either from NAIRI_CONFIG_DIR
// environment variable (or legacy EKSEC_CONFIG_DIR) or the default ~/.config/eksecd
func GetConfigDir() (string, error) {
	// Check if NAIRI_CONFIG_DIR is set, fall back to legacy EKSEC_CONFIG_DIR
	configDir := os.Getenv("NAIRI_CONFIG_DIR")
	if configDir == "" {
		configDir = os.Getenv("EKSEC_CONFIG_DIR") // Legacy env var
	}
	if configDir != "" {
		// Expand ~ if present
		if len(configDir) >= 2 && configDir[:2] == "~/" {
			homeDir, err := os.UserHomeDir()
			if err != nil {
				return "", fmt.Errorf("failed to get home directory: %w", err)
			}
			configDir = filepath.Join(homeDir, configDir[2:])
		}

		if err := os.MkdirAll(configDir, 0755); err != nil {
			return "", fmt.Errorf("failed to create config directory: %w", err)
		}

		return configDir, nil
	}

	// Default to ~/.config/eksecd
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}

	configDir = filepath.Join(homeDir, ".config", "eksecd")

	if err := os.MkdirAll(configDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create config directory: %w", err)
	}

	return configDir, nil
}

// GetOutboundAttachmentsDir returns the directory path for storing outbound attachments for a given job
// and creates the directory if it doesn't exist. Per-job subdirectories prevent file leakage between concurrent jobs.
// The job ID must be a plain file name, so the folder is always one level below the attachments folder.
// The job's folder is always a real folder: anything else in its place is removed, never what it points to,
// and a fresh folder is made. Everything below the attachments folder is done through a handle opened in it.
func GetOutboundAttachmentsDir(jobID string) (string, error) {
	if !isPlainFileName(jobID) {
		return "", fmt.Errorf("job ID %q can't be used as a folder name", jobID)
	}
	configDir, err := GetConfigDir()
	if err != nil {
		return "", fmt.Errorf("failed to get config directory: %w", err)
	}

	attachmentsDir := filepath.Join(configDir, "attachments")
	if err := os.MkdirAll(attachmentsDir, 0775); err != nil {
		return "", fmt.Errorf("failed to create outbound attachments directory: %w", err)
	}
	attachments, err := os.OpenRoot(attachmentsDir)
	if err != nil {
		return "", fmt.Errorf("failed to open outbound attachments directory: %w", err)
	}
	defer func() { _ = attachments.Close() }()

	attachmentsFolder, err := attachments.OpenFile(".", os.O_RDONLY|openWithoutBlocking, 0)
	if err != nil {
		return "", fmt.Errorf("failed to open outbound attachments directory: %w", err)
	}
	defer func() { _ = attachmentsFolder.Close() }()
	jobFolder, err := openRealFolder(attachments, jobID)
	if err != nil {
		return "", fmt.Errorf("failed to create outbound attachments directory: %w", err)
	}
	defer func() { _ = jobFolder.Close() }()

	// Explicitly chmod to ensure group-writable regardless of umask.
	// In managed mode, eksecd runs as ccagent but agents run as agentrunner
	// (which is in the ccagent group). Without group-write, agents can't save files.
	// The chmod acts on the opened folder, so it never follows a link.
	for _, folder := range []*os.File{attachmentsFolder, jobFolder} {
		if err := folder.Chmod(0775); err != nil {
			return "", fmt.Errorf("failed to set permissions on %s: %w", folder.Name(), err)
		}
	}

	return filepath.Join(attachmentsDir, jobID), nil
}

var errNotARealFolder = errors.New("not a real folder")

// openRealFolder opens name in root as a real folder. An entry in its place that is a link or anything else
// is removed itself, never what it points to, and a fresh folder is made.
func openRealFolder(root *os.Root, name string) (*os.File, error) {
	info, err := root.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	case !isRealFolder(info):
		log.Warn("Replacing the outbound attachments folder of job %s: it was not a folder", name)
		if err := root.Remove(name); err != nil {
			return nil, err
		}
	}
	if err := root.Mkdir(name, 0775); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}

	checked, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	folder, err := root.OpenFile(name, os.O_RDONLY|openWithoutBlocking, 0)
	if err != nil {
		return nil, err
	}
	if opened, err := folder.Stat(); err != nil || !isRealFolder(checked) || !os.SameFile(checked, opened) {
		_ = folder.Close()
		return nil, errNotARealFolder
	}
	return folder, nil
}

// isRealFolder is false for a link to a folder and for a Windows junction.
func isRealFolder(info fs.FileInfo) bool {
	return info.Mode().Type() == fs.ModeDir
}

func isPlainFileName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\`)
}

func (em *EnvManager) Load() error {
	em.mu.Lock()
	defer em.mu.Unlock()

	if _, err := os.Stat(em.envPath); os.IsNotExist(err) {
		log.Debug("No .env file found at %s, using system environment variables only", em.envPath)
		return nil
	}

	envMap, err := godotenv.Read(em.envPath)
	if err != nil {
		return fmt.Errorf("failed to read .env file: %w", err)
	}

	for key, value := range envMap {
		em.envVars[key] = value
		_ = os.Setenv(key, value)
	}

	log.Debug("Loaded %d environment variables from %s", len(envMap), em.envPath)
	return nil
}

func (em *EnvManager) Get(key string) string {
	em.mu.RLock()
	defer em.mu.RUnlock()

	if value, exists := em.envVars[key]; exists {
		return value
	}

	return os.Getenv(key)
}

func (em *EnvManager) Set(key, value string) error {
	em.mu.Lock()
	defer em.mu.Unlock()

	// Update in-memory map
	em.envVars[key] = value

	// Update process environment
	if err := os.Setenv(key, value); err != nil {
		return fmt.Errorf("failed to set environment variable: %w", err)
	}

	return nil
}

// ApplyBackendVars sets the backend's env vars and drops the ones an earlier call set that the
// backend no longer has, restoring the value each one hid. An empty vars drops them all.
func (em *EnvManager) ApplyBackendVars(vars map[string]string) error {
	em.mu.Lock()
	defer em.mu.Unlock()

	if em.backendKeys == nil {
		em.backendKeys = make(map[string]priorValue)
	}

	for key, prior := range em.backendKeys {
		if _, kept := vars[key]; kept {
			continue
		}
		delete(em.backendKeys, key)
		if err := em.restore(key, prior); err != nil {
			return err
		}
	}

	for key, value := range vars {
		if _, owned := em.backendKeys[key]; !owned {
			em.backendKeys[key] = em.currentValue(key)
		}
		em.envVars[key] = value
		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("failed to set environment variable %s: %w", key, err)
		}
	}

	return nil
}

// restore puts back the value a backend var hid, or unsets the key if it had none. Caller holds mu.
func (em *EnvManager) restore(key string, prior priorValue) error {
	if !prior.set {
		delete(em.envVars, key)
		if err := os.Unsetenv(key); err != nil {
			return fmt.Errorf("failed to unset environment variable %s: %w", key, err)
		}
		return nil
	}
	em.envVars[key] = prior.value
	if err := os.Setenv(key, prior.value); err != nil {
		return fmt.Errorf("failed to restore environment variable %s: %w", key, err)
	}
	return nil
}

func (em *EnvManager) currentValue(key string) priorValue {
	if value, ok := em.envVars[key]; ok {
		return priorValue{value: value, set: true}
	}
	value, ok := os.LookupEnv(key)
	return priorValue{value: value, set: ok}
}

func (em *EnvManager) Reload() error {
	em.mu.Lock()
	defer em.mu.Unlock()

	if _, err := os.Stat(em.envPath); os.IsNotExist(err) {
		log.Debug("No .env file found at %s during reload", em.envPath)
		return nil
	}

	envMap, err := godotenv.Read(em.envPath)
	if err != nil {
		return fmt.Errorf("failed to reload .env file: %w", err)
	}

	// Update/add keys from the .env file
	for key, value := range envMap {
		em.envVars[key] = value
		_ = os.Setenv(key, value)
	}

	log.Info("Reloaded %d environment variables from %s", len(envMap), em.envPath)

	// Call all registered reload hooks
	em.callHooks()

	return nil
}

func (em *EnvManager) StartPeriodicRefresh(interval time.Duration) {
	em.ticker = time.NewTicker(interval)

	go func() {
		log.Info("Started periodic environment variable refresh every %s", interval)

		for {
			select {
			case <-em.ticker.C:
				if err := em.Reload(); err != nil {
					log.Error("Failed to reload environment variables: %v", err)
				}
			case <-em.stopChan:
				log.Info("Stopping periodic environment variable refresh")
				return
			}
		}
	}()
}

func (em *EnvManager) Stop() {
	if em.ticker != nil {
		em.ticker.Stop()
	}

	close(em.stopChan)
}

func (em *EnvManager) RegisterReloadHook(hook func()) {
	em.mu.Lock()
	defer em.mu.Unlock()

	em.hooks = append(em.hooks, hook)
	log.Debug("Registered reload hook, total hooks: %d", len(em.hooks))
}

func (em *EnvManager) callHooks() {
	for i, hook := range em.hooks {
		func(idx int, h func()) {
			defer func() {
				if r := recover(); r != nil {
					log.Error("Reload hook %d panicked: %v", idx, r)
				}
			}()

			log.Debug("Executing reload hook %d", idx)
			h()
		}(i, hook)
	}
}
