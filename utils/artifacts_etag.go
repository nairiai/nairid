package utils

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"nairid/core/log"
)

// artifactsETagRecord is the last full artifact download: what it was made for, the ETag the
// backend sent with it, and every file it wrote.
type artifactsETagRecord struct {
	Key   string           `json:"key"`
	ETag  string           `json:"etag"`
	Files []downloadedFile `json:"files"`
}

type downloadedFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

func artifactsETagPath() (string, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}
	return filepath.Join(homeDir, ".config", "eksecd", "artifacts-etag.json"), nil
}

// ArtifactsETag returns the ETag to send as If-None-Match: the last full download's, if it was made
// for key and the artifact folders hold exactly the files it wrote, unchanged. Otherwise "".
func ArtifactsETag(key string) string {
	etag, err := recordedArtifactsETag(key)
	if err != nil {
		log.Info("📦 Downloading every artifact: %v", err)
		return ""
	}
	return etag
}

func recordedArtifactsETag(key string) (string, error) {
	path, err := artifactsETagPath()
	if err != nil {
		return "", err
	}
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", errors.New("no earlier download recorded")
	}
	if err != nil {
		return "", err
	}
	var record artifactsETagRecord
	if err := json.Unmarshal(content, &record); err != nil {
		return "", fmt.Errorf("unreadable record %s: %w", path, err)
	}
	if record.Key != key || record.ETag == "" {
		return "", errors.New("the last download was for another agent, nairid version or MCP setup")
	}
	if err := checkDownloadedFiles(record.Files); err != nil {
		return "", err
	}
	return record.ETag, nil
}

// checkDownloadedFiles fails when a recorded file is missing or changed, or when an artifact folder
// holds a file the download did not write.
func checkDownloadedFiles(files []downloadedFile) error {
	recorded := make(map[string]bool, len(files))
	for _, file := range files {
		sum, err := fileSHA256(file.Path)
		if err != nil {
			return fmt.Errorf("%s can't be read: %w", file.Path, err)
		}
		if sum != file.SHA256 {
			return fmt.Errorf("%s changed", file.Path)
		}
		recorded[file.Path] = true
	}
	for _, folder := range []func() (string, error){GetEksecdRulesDir, GetEksecdMCPDir, GetEksecdSkillsDir} {
		dir, err := folder()
		if err != nil {
			return err
		}
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			// The processors read only the files at the top of each folder.
			if !entry.IsDir() && !recorded[filepath.Join(dir, entry.Name())] {
				return fmt.Errorf("%s was not downloaded", filepath.Join(dir, entry.Name()))
			}
		}
	}
	return nil
}

// ForgetArtifactsETag drops the record before the artifact folders change, so a download that
// stops halfway never lets a later start skip one.
func ForgetArtifactsETag() error {
	path, err := artifactsETagPath()
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to remove %s: %w", path, err)
	}
	return nil
}

// RememberArtifactsETag records a full download made for key: the ETag the backend sent with it
// and the files it wrote at locations.
func RememberArtifactsETag(key, etag string, locations []string) error {
	record := artifactsETagRecord{Key: key, ETag: etag, Files: make([]downloadedFile, 0, len(locations))}
	for _, location := range locations {
		expanded, err := ExpandHomeDir(location)
		if err != nil {
			return err
		}
		path := filepath.Clean(expanded)
		sum, err := fileSHA256(path)
		if err != nil {
			return fmt.Errorf("failed to read %s: %w", path, err)
		}
		record.Files = append(record.Files, downloadedFile{Path: path, SHA256: sum})
	}
	content, err := json.Marshal(record)
	if err != nil {
		return err
	}
	path, err := artifactsETagPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("failed to create %s: %w", filepath.Dir(path), err)
	}
	// Renamed into place, so a crash mid-write leaves no half record.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, content, 0600); err != nil {
		return fmt.Errorf("failed to write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
