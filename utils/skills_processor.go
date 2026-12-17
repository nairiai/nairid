package utils

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"nairid/core/log"
)

// maxSkillEntryBytes caps how far one skill file may expand, since the sizes a zip declares are not trusted.
const maxSkillEntryBytes = 64 << 20

// SkillsProcessor defines the interface for processing agent-specific skills
type SkillsProcessor interface {
	// ProcessSkills processes skills from the eksecd skills directory
	// and extracts them to the agent-specific location.
	// targetHomeDir specifies the home directory to deploy skills to.
	// If empty, uses the current user's home directory.
	ProcessSkills(targetHomeDir string) error
}

// GetEksecdSkillsDir returns the path to the eksecd skills directory
func GetEksecdSkillsDir() (string, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}

	return filepath.Join(homeDir, ".config", "eksecd", "skills"), nil
}

// GetSkillFiles returns a list of skill files (.zip or .skill) in the eksecd skills directory
func GetSkillFiles() ([]string, error) {
	skillsDir, err := GetEksecdSkillsDir()
	if err != nil {
		return nil, err
	}

	// Check if skills directory exists
	if _, err := os.Stat(skillsDir); os.IsNotExist(err) {
		log.Info("🎯 Skills directory does not exist: %s", skillsDir)
		return []string{}, nil
	}

	// Read directory
	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		return nil, fmt.Errorf("failed to read skills directory: %w", err)
	}

	// Filter skill files (.zip or .skill extensions)
	var skillFiles []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}

		lowerName := strings.ToLower(entry.Name())
		if strings.HasSuffix(lowerName, ".zip") || strings.HasSuffix(lowerName, ".skill") {
			skillFiles = append(skillFiles, filepath.Join(skillsDir, entry.Name()))
		}
	}

	return skillFiles, nil
}

// CleanEksecdSkillsDir removes all files from the eksecd skills directory
// This should be called before downloading new skills from the server to ensure
// stale skills that were deleted on the server are also removed locally.
func CleanEksecdSkillsDir() error {
	skillsDir, err := GetEksecdSkillsDir()
	if err != nil {
		return err
	}

	// Check if skills directory exists
	if _, err := os.Stat(skillsDir); os.IsNotExist(err) {
		log.Info("🎯 Skills directory does not exist, nothing to clean: %s", skillsDir)
		return nil
	}

	log.Info("🎯 Cleaning eksecd skills directory: %s", skillsDir)

	// Remove and recreate the directory to ensure a clean state
	if err := os.RemoveAll(skillsDir); err != nil {
		return fmt.Errorf("failed to remove skills directory: %w", err)
	}

	// Recreate empty directory
	if err := os.MkdirAll(skillsDir, 0755); err != nil {
		return fmt.Errorf("failed to recreate skills directory: %w", err)
	}

	log.Info("✅ Successfully cleaned eksecd skills directory")
	return nil
}

// ExtractSkillNameFromFilename extracts the skill name from the filename by removing the attachment ID suffix
// Example: "code-reviewer-a1b2c3.zip" -> "code-reviewer"
// Example: "code-reviewer-a1b2c3.skill" -> "code-reviewer"
func ExtractSkillNameFromFilename(filename string) string {
	// Remove extension (.zip or .skill)
	name := strings.TrimSuffix(filename, ".zip")
	name = strings.TrimSuffix(name, ".skill")

	// Find the last hyphen followed by exactly 6 characters (attachment ID)
	// Walk backwards to find the pattern -{6 chars}
	if len(name) > 7 {
		lastPart := name[len(name)-7:]
		if lastPart[0] == '-' {
			// Verify the last 6 characters look like an attachment ID (alphanumeric)
			isAttachmentID := true
			for _, ch := range lastPart[1:] {
				if (ch < 'a' || ch > 'z') && (ch < 'A' || ch > 'Z') && (ch < '0' || ch > '9') {
					isAttachmentID = false
					break
				}
			}
			if isAttachmentID {
				return name[:len(name)-7]
			}
		}
	}

	// Fallback: return the full name without extension
	return name
}

// extractZip hands each file of a ZIP to write, at its path under targetDir.
// Handles ZIP files with or without a single root directory, stripping the root if present
// Prevents zip slip attacks by validating all paths stay within target directory
// Processes in memory to avoid leaving temporary files
func extractZip(zipPath, targetDir string, write func(path string, content []byte, perm os.FileMode) error) error {
	// Read the entire ZIP file into memory
	zipData, err := os.ReadFile(zipPath)
	if err != nil {
		return fmt.Errorf("failed to read zip file: %w", err)
	}

	// Create a bytes reader for in-memory processing
	zipReader, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		return fmt.Errorf("failed to open zip reader: %w", err)
	}

	// Detect if ZIP has a single root directory that should be stripped
	rootDir := detectSingleRootDirectory(zipReader)

	// Extract each file
	for _, file := range zipReader.File {
		// Skip directories
		if file.FileInfo().IsDir() {
			continue
		}

		// Skip OS-generated metadata entries (e.g. __MACOSX/, .DS_Store)
		if isZipMetadataEntry(file.Name) {
			continue
		}

		// Determine the target path
		targetPath := file.Name
		if rootDir != "" {
			// Strip the root directory
			if !strings.HasPrefix(targetPath, rootDir+"/") {
				continue // Skip files not in root directory
			}
			targetPath = strings.TrimPrefix(targetPath, rootDir+"/")
		}

		// Skip if path is now empty
		if targetPath == "" {
			continue
		}

		// Prevent zip slip attack - validate path stays within target directory
		fullPath := filepath.Join(targetDir, targetPath)
		if !strings.HasPrefix(filepath.Clean(fullPath), filepath.Clean(targetDir)) {
			return fmt.Errorf("zip slip attack detected: path %s escapes target directory", targetPath)
		}

		// Extract file content
		if err := extractZipFile(file, fullPath, write); err != nil {
			return fmt.Errorf("failed to extract %s: %w", targetPath, err)
		}
	}

	return nil
}

// isZipMetadataEntry checks if a ZIP entry is OS-generated metadata that should be skipped.
// This includes macOS __MACOSX/ resource fork directories and .DS_Store files.
func isZipMetadataEntry(name string) bool {
	return strings.HasPrefix(name, "__MACOSX/") || name == "__MACOSX" ||
		filepath.Base(name) == ".DS_Store"
}

// detectSingleRootDirectory checks if all files in the ZIP are under a single root directory
// Returns the root directory name if found, empty string otherwise
// Ignores OS-generated metadata entries (e.g. __MACOSX/) when detecting the root.
func detectSingleRootDirectory(zipReader *zip.Reader) string {
	if len(zipReader.File) == 0 {
		return ""
	}

	var rootDir string
	for _, file := range zipReader.File {
		// Skip OS-generated metadata entries
		if isZipMetadataEntry(file.Name) {
			continue
		}

		// Get the first component of the path
		parts := strings.Split(file.Name, "/")
		if len(parts) == 0 {
			return ""
		}

		firstComponent := parts[0]

		// Initialize root directory from first file
		if rootDir == "" {
			rootDir = firstComponent
			continue
		}

		// Check if this file is under the same root
		if firstComponent != rootDir {
			return "" // Multiple roots found
		}
	}

	return rootDir
}

// extractZipFile extracts a single file from a ZIP archive
func extractZipFile(file *zip.File, targetPath string, write func(path string, content []byte, perm os.FileMode) error) error {
	// Open the file from ZIP
	rc, err := file.Open()
	if err != nil {
		return fmt.Errorf("failed to open file in zip: %w", err)
	}
	defer func() { _ = rc.Close() }()

	content, err := readZipEntry(rc, maxSkillEntryBytes)
	if err != nil {
		return err
	}

	// Preserve the execute bit from the original file in the ZIP archive.
	// Skills often contain shell scripts (.sh) that need to be executable.
	// Without this, agents waste turns running chmod +x at runtime.
	perm := file.Mode().Perm()
	if perm == 0 {
		perm = 0644
	}

	// Write to target path
	if err := write(targetPath, content, perm); err != nil {
		return fmt.Errorf("failed to write file: %w", err)
	}

	return nil
}

// readZipEntry reads at most maxBytes, counting the bytes actually read.
func readZipEntry(r io.Reader, maxBytes int64) ([]byte, error) {
	content, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read file content: %w", err)
	}
	if int64(len(content)) > maxBytes {
		return nil, fmt.Errorf("file expands to more than %d MB", maxBytes>>20)
	}
	return content, nil
}

// deploySkills replaces skillsDir, under the home directory, with one directory per skill.
// targetHomeDir specifies the home directory to deploy skills to.
// If empty, uses the current user's home directory.
func deploySkills(agentName, targetHomeDir string, skillsDir ...string) error {
	log.Info("🎯 Processing skills for %s agent", agentName)

	skillFiles, err := GetSkillFiles()
	if err != nil {
		return fmt.Errorf("failed to get skill files: %w", err)
	}
	log.Info("🎯 Found %d skill file(s) to process", len(skillFiles))

	homeDir, err := resolveHomeDir(targetHomeDir)
	if err != nil {
		return err
	}
	dir := filepath.Join(append([]string{homeDir}, skillsDir...)...)
	skillDirs := make([]string, len(skillFiles))
	for i, skillFile := range skillFiles {
		skillDirs[i] = filepath.Join(dir, ExtractSkillNameFromFilename(filepath.Base(skillFile)))
	}

	// Runs even with no skill files, so skills disabled on the server are removed.
	err = replaceDirAsTargetUser(dir, skillDirs, fmt.Sprintf("%d skill(s)", len(skillFiles)), warnSkillsNotRemoved, func(w *dirWriter) error {
		for i, skillFile := range skillFiles {
			extractSkill(w, skillFile, skillDirs[i])
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("failed to deploy %s skills: %w", agentName, err)
	}

	log.Info("✅ Successfully processed %d skill(s) for %s", len(skillFiles), agentName)
	return nil
}

// warnSkillsNotRemoved lets a deploy go on over a skills dir it couldn't empty, as it always has.
func warnSkillsNotRemoved(err error) {
	log.Info("⚠️  Failed to remove existing skills directory: %v", err)
}

// extractSkill writes one skill ZIP to its directory. A bad ZIP is logged and skipped.
func extractSkill(w *dirWriter, skillFile, targetSkillDir string) {
	skillName := ExtractSkillNameFromFilename(filepath.Base(skillFile))
	skillMdPath := filepath.Join(targetSkillDir, "SKILL.md")
	hasSkillMd := false
	err := extractZip(skillFile, targetSkillDir, func(path string, content []byte, perm os.FileMode) error {
		hasSkillMd = hasSkillMd || path == skillMdPath
		return w.writeFile(path, content, perm)
	})
	if err != nil {
		log.Info("⚠️  Failed to extract skill %s: %v", skillName, err)
		return
	}
	if !hasSkillMd {
		log.Info("⚠️  Missing SKILL.md in skill %s", skillName)
	}
}

// ClaudeCodeSkillsProcessor handles skills processing for Claude Code
type ClaudeCodeSkillsProcessor struct{}

// NewClaudeCodeSkillsProcessor creates a new Claude Code skills processor
func NewClaudeCodeSkillsProcessor() *ClaudeCodeSkillsProcessor {
	return &ClaudeCodeSkillsProcessor{}
}

// ProcessSkills implements SkillsProcessor for Claude Code, deploying to ~/.claude/skills/
func (p *ClaudeCodeSkillsProcessor) ProcessSkills(targetHomeDir string) error {
	return deploySkills("Claude Code", targetHomeDir, ".claude", "skills")
}

// OpenCodeSkillsProcessor handles skills processing for OpenCode
type OpenCodeSkillsProcessor struct{}

// NewOpenCodeSkillsProcessor creates a new OpenCode skills processor
func NewOpenCodeSkillsProcessor() *OpenCodeSkillsProcessor {
	return &OpenCodeSkillsProcessor{}
}

// ProcessSkills implements SkillsProcessor for OpenCode, deploying to ~/.config/opencode/skill/
func (p *OpenCodeSkillsProcessor) ProcessSkills(targetHomeDir string) error {
	return deploySkills("OpenCode", targetHomeDir, ".config", "opencode", "skill")
}

// CodexSkillsProcessor handles skills processing for Codex
type CodexSkillsProcessor struct{}

// NewCodexSkillsProcessor creates a new Codex skills processor
func NewCodexSkillsProcessor() *CodexSkillsProcessor {
	return &CodexSkillsProcessor{}
}

// ProcessSkills implements SkillsProcessor for Codex, deploying to ~/.codex/skills/
func (p *CodexSkillsProcessor) ProcessSkills(targetHomeDir string) error {
	return deploySkills("Codex", targetHomeDir, ".codex", "skills")
}

// NoOpSkillsProcessor is a no-op implementation for agents that don't support skills
type NoOpSkillsProcessor struct{}

// NewNoOpSkillsProcessor creates a new no-op skills processor
func NewNoOpSkillsProcessor() *NoOpSkillsProcessor {
	return &NoOpSkillsProcessor{}
}

// ProcessSkills implements SkillsProcessor with no operation
func (p *NoOpSkillsProcessor) ProcessSkills(targetHomeDir string) error {
	log.Info("🎯 Skills processing not supported for this agent type")
	return nil
}
