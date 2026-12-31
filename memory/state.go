package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"nairid/core/log"
)

// syncState is what nairid remembers of the last sync, in its state file.
type syncState struct {
	AgentID string `json:"agent_id"`
	// Identity names the backend, agent and key that AgentID came from.
	Identity string `json:"identity"`
	Enabled  bool   `json:"enabled"`
	// Removing says memory went off and the folder may not be gone yet. Files then still says what Nairi has.
	Removing bool `json:"removing,omitempty"`
	// Token is in the folder's marker file too while Files describes that folder, so that a file missing there was
	// deleted. They differ once the folder was replaced, another nairid was there, or a sync did not get to its end.
	Token string `json:"token,omitempty"`
	// Revision is the last one of which everything reached the folder.
	Revision int64 `json:"revision"`
	// ETag is "" when the folder may lack something Nairi has, so the next download is a full one.
	ETag  string               `json:"etag,omitempty"`
	Files map[string]fileState `json:"files,omitempty"`
	// Refused are files the backend would not save, so they are not sent again until something changes.
	Refused map[string]refusedFile `json:"refused,omitempty"`
}

type fileState struct {
	Revision int64  `json:"revision"`
	Hash     string `json:"hash"`
}

type refusedFile struct {
	Hash   string `json:"hash"`
	Status string `json:"status"`
}

func hashOf(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// loadState returns nil when nothing was synced yet, or when the file can't be understood.
func loadState(path string) (*syncState, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read the memory sync state: %w", err)
	}
	var state syncState
	if err := json.Unmarshal(data, &state); err != nil {
		log.Warn("🧠 The memory sync state is damaged, starting over: %v", err)
		return nil, nil
	}
	if state.Files == nil {
		state.Files = map[string]fileState{}
	}
	if state.Refused == nil {
		state.Refused = map[string]refusedFile{}
	}
	return &state, nil
}

func (s *syncState) save(path string) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to encode the memory sync state: %w", err)
	}
	if existing, err := os.ReadFile(path); err == nil && string(existing) == string(data) {
		return nil
	}
	temp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("failed to save the memory sync state: %w", err)
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	_, err = temp.Write(data)
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(temp.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("failed to save the memory sync state: %w", err)
	}
	return nil
}
