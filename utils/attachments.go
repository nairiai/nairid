package utils

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"nairid/clients"
	"nairid/core/env"
	"nairid/core/log"
	"nairid/models"
)

// DetermineFileExtensionFromMagicBytes inspects the first few bytes of content
// to determine the file type and returns the appropriate file extension
func DetermineFileExtensionFromMagicBytes(content []byte) string {
	if len(content) == 0 {
		return ".bin"
	}

	// PNG: 89 50 4E 47 0D 0A 1A 0A
	if len(content) >= 8 && bytes.Equal(content[:8], []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}) {
		return ".png"
	}

	// JPEG: FF D8 FF
	if len(content) >= 3 && bytes.Equal(content[:3], []byte{0xFF, 0xD8, 0xFF}) {
		return ".jpg"
	}

	// GIF: GIF87a or GIF89a
	if len(content) >= 6 {
		gifHeader := string(content[:6])
		if gifHeader == "GIF87a" || gifHeader == "GIF89a" {
			return ".gif"
		}
	}

	// PDF: %PDF
	if len(content) >= 4 && string(content[:4]) == "%PDF" {
		return ".pdf"
	}

	// ZIP: 50 4B 03 04 (also used by docx, xlsx, etc.)
	if len(content) >= 4 && bytes.Equal(content[:4], []byte{0x50, 0x4B, 0x03, 0x04}) {
		return ".zip"
	}

	// BMP: 42 4D
	if len(content) >= 2 && bytes.Equal(content[:2], []byte{0x42, 0x4D}) {
		return ".bmp"
	}

	// ICO: 00 00 01 00
	if len(content) >= 4 && bytes.Equal(content[:4], []byte{0x00, 0x00, 0x01, 0x00}) {
		return ".ico"
	}

	// GZIP: 1F 8B
	if len(content) >= 2 && bytes.Equal(content[:2], []byte{0x1F, 0x8B}) {
		return ".gz"
	}

	// RAR: 52 61 72 21
	if len(content) >= 4 && bytes.Equal(content[:4], []byte{0x52, 0x61, 0x72, 0x21}) {
		return ".rar"
	}

	// 7z: 37 7A BC AF 27 1C
	if len(content) >= 6 && bytes.Equal(content[:6], []byte{0x37, 0x7A, 0xBC, 0xAF, 0x27, 0x1C}) {
		return ".7z"
	}

	// BZ2: 42 5A 68
	if len(content) >= 3 && bytes.Equal(content[:3], []byte{0x42, 0x5A, 0x68}) {
		return ".bz2"
	}

	// WebP: RIFF....WEBP
	if len(content) >= 12 && bytes.Equal(content[:4], []byte{0x52, 0x49, 0x46, 0x46}) &&
		bytes.Equal(content[8:12], []byte{0x57, 0x45, 0x42, 0x50}) {
		return ".webp"
	}

	// Old MS Office: D0 CF 11 E0
	if len(content) >= 4 && bytes.Equal(content[:4], []byte{0xD0, 0xCF, 0x11, 0xE0}) {
		return ".doc"
	}

	// Check for shell script: #!/
	if len(content) >= 2 && string(content[:2]) == "#!" {
		return ".sh"
	}

	// Check for PHP: <?php
	if len(content) >= 5 && string(content[:5]) == "<?php" {
		return ".php"
	}

	// Check for XML: <?xml
	if len(content) >= 5 && string(content[:5]) == "<?xml" {
		return ".xml"
	}

	// Check if it's plain text (valid UTF-8 with printable characters)
	if isPlainText(content) {
		return ".txt"
	}

	// Default to binary
	return ".bin"
}

// isPlainText checks if content appears to be plain text
func isPlainText(content []byte) bool {
	if !utf8.Valid(content) {
		return false
	}

	// Check first 512 bytes (or entire content if smaller)
	sample := content
	if len(content) > 512 {
		sample = content[:512]
	}

	// Count printable characters
	printableCount := 0
	for _, b := range sample {
		// Printable ASCII, tab, newline, carriage return
		if (b >= 32 && b <= 126) || b == 9 || b == 10 || b == 13 {
			printableCount++
		}
	}

	// If more than 95% are printable, consider it text
	threshold := float64(len(sample)) * 0.95
	return float64(printableCount) >= threshold
}

// GetAttachmentsDir returns the directory path for storing attachments for a given session
// and creates the directory if it doesn't exist
func GetAttachmentsDir(sessionID string) (string, error) {
	dir := filepath.Join(env.AttachmentsDir.Path(), sessionID)

	// Create directory if it doesn't exist
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", fmt.Errorf("failed to create attachments directory: %w", err)
	}

	return dir, nil
}

// FetchAndStoreAttachment fetches an attachment from the API and stores it as a binary file
// Returns the absolute path to the stored file
func FetchAndStoreAttachment(client *clients.AgentsApiClient, attachmentID string, sessionID string) (string, error) {
	if !isFileName(attachmentID) {
		return "", fmt.Errorf("attachment ID %q can't be used as a file name", attachmentID)
	}

	// Fetch attachment from API
	attachmentResp, err := client.FetchAttachment(attachmentID)
	if err != nil {
		return "", fmt.Errorf("failed to fetch attachment %s: %w", attachmentID, err)
	}

	// Validate content is not empty
	if attachmentResp.Data == "" {
		return "", fmt.Errorf("attachment data is empty for ID %s", attachmentID)
	}

	// Decode base64 content
	content, err := base64.StdEncoding.DecodeString(attachmentResp.Data)
	if err != nil {
		return "", fmt.Errorf("invalid base64 content in attachment %s: %w", attachmentID, err)
	}

	// Check decoded content is not empty
	if len(content) == 0 {
		return "", fmt.Errorf("decoded attachment content is empty for ID %s", attachmentID)
	}

	// Determine file extension from magic bytes
	ext := DetermineFileExtensionFromMagicBytes(content)

	// Get attachments directory
	dir, err := GetAttachmentsDir(sessionID)
	if err != nil {
		return "", err
	}

	// Named by ID because a job's directory spans all its messages and turns.
	filePath := filepath.Join(dir, attachmentID+ext)

	// Write binary content to file
	if err := os.WriteFile(filePath, content, 0644); err != nil {
		return "", fmt.Errorf("failed to write attachment file: %w", err)
	}

	return filePath, nil
}

func isFileName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\`)
}

// FormatAttachmentsText formats a list of file paths into a text block
// suitable for appending to agent prompts
func FormatAttachmentsText(filePaths []string) string {
	if len(filePaths) == 0 {
		return ""
	}

	var builder strings.Builder
	builder.WriteString("---\n")
	builder.WriteString("Attachments:\n")
	for _, path := range filePaths {
		fmt.Fprintf(&builder, "- %s\n", path)
	}

	return builder.String()
}

var (
	errNotRegularFile       = errors.New("not a regular file")
	errHardLinked           = errors.New("the file has more than one link")
	errOutboundFolderIsLink = errors.New("the outbound attachments folder is a link or not a folder")
)

// ScanOutboundAttachments lists the regular files in the outbound attachments directory for a given job.
// Links, hard-linked files and other special files are skipped.
func ScanOutboundAttachments(jobID string) ([]string, error) {
	folder, dir, err := openOutboundFolder(jobID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = folder.Close() }()

	names, skipped, err := regularFileNames(folder)
	if err != nil {
		return nil, err
	}
	for _, name := range skipped {
		log.Warn("Skipping outbound attachment %s: only regular files that are not links are uploaded", name)
	}

	var paths []string
	for _, name := range names {
		paths = append(paths, filepath.Join(dir, name))
	}

	return paths, nil
}

// NewestOutboundAttachment returns when the last of the files a turn leaves for its reply was saved, or the zero
// time when there is none. A file moved or copied into the folder counts from then, whatever its own date says.
// Files that were requested don't count unless they were saved again since.
func NewestOutboundAttachment(jobID string, requested *RequestedFiles) (time.Time, error) {
	folder, _, err := openOutboundFolder(jobID)
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = folder.Close() }()
	names, _, err := regularFileNames(folder)
	if err != nil {
		return time.Time{}, err
	}
	var newest time.Time
	for _, name := range names {
		info, err := folder.Lstat(name)
		if err != nil {
			continue
		}
		if saved := savedAt(info); saved.After(newest) && !requested.has(jobID, name, saved) {
			newest = saved
		}
	}
	return newest, nil
}

// OutboundFiles is what became of the files a turn left for its reply.
type OutboundFiles struct {
	AttachmentIDs []string
	Unsent        []models.UnsentFile // kept on disk, to upload before the reply is sent
	Notes         string              // for the reply: the files it will not have
}

// UploadOutboundAttachments scans the outbound attachments directory for a job and uploads each regular file
// to the backend. A file whose upload may work later is kept in unsent for the reply.
func UploadOutboundAttachments(
	client *clients.AgentsApiClient, unsent *UnsentFiles, jobID, replyID string,
) (OutboundFiles, error) {
	var files OutboundFiles
	folder, _, err := openOutboundFolder(jobID)
	if err != nil {
		return files, fmt.Errorf("failed to scan outbound attachments: %w", err)
	}
	defer func() { _ = folder.Close() }()

	names, _, err := regularFileNames(folder)
	if err != nil {
		return files, fmt.Errorf("failed to scan outbound attachments: %w", err)
	}

	for number, name := range names {
		resp, err := uploadRegularFile(context.Background(), client, folder, name, name)
		if err == nil {
			files.AttachmentIDs = append(files.AttachmentIDs, resp.AttachmentID)
			continue
		}
		if UploadCanSucceedLater(err) {
			log.Warn("\u26a0\ufe0f Outbound attachment %s not uploaded, trying again before the reply is sent: %v", name, err)
			var kept models.UnsentFile
			if kept, err = unsent.keep(folder, name, replyID, number); err == nil {
				files.Unsent = append(files.Unsent, kept)
				continue
			}
		}
		var tooLarge *fileTooLargeError
		if errors.As(err, &tooLarge) {
			log.Warn("Skipping outbound attachment %s: %v", name, tooLarge)
		} else {
			log.Warn("\u26a0\ufe0f Failed to upload outbound attachment %s: %v", name, err)
		}
		files.Notes += MissingFileNote(name, err)
	}

	return files, nil
}

// openOutboundFolder opens a job's outbound folder only if no part of it below the attachments root is a link,
// and only if the folder it opened is the one it checked.
func openOutboundFolder(jobID string) (*os.Root, string, error) {
	dir, err := env.GetOutboundAttachmentsDir(jobID)
	if err != nil {
		return nil, "", fmt.Errorf("failed to get outbound attachments dir: %w", err)
	}
	configDir, err := env.GetConfigDir()
	if err != nil {
		return nil, "", fmt.Errorf("failed to get config directory: %w", err)
	}

	path := filepath.Join(configDir, "attachments")
	rel, err := filepath.Rel(path, dir)
	if err != nil {
		return nil, "", fmt.Errorf("failed to read outbound attachments dir: %w", err)
	}
	var checked os.FileInfo
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		path = filepath.Join(path, part)
		if checked, err = os.Lstat(path); err != nil {
			return nil, "", fmt.Errorf("failed to read outbound attachments dir: %w", err)
		}
		if checked.Mode().Type() != fs.ModeDir {
			return nil, "", errOutboundFolderIsLink
		}
	}

	folder, err := openSameFolder(dir, checked)
	if err != nil {
		return nil, "", err
	}
	return folder, dir, nil
}

// openSameFolder opens dir only if it is still the folder that was checked. Anything put in its place that is not
// a folder, such as a FIFO, fails the open instead of blocking it.
func openSameFolder(dir string, checked os.FileInfo) (*os.Root, error) {
	folder, err := os.OpenRoot(dir + openOnlyAFolder)
	if err != nil {
		return nil, fmt.Errorf("failed to read outbound attachments dir: %w", err)
	}
	if opened, err := folder.Stat("."); err != nil || !os.SameFile(checked, opened) {
		_ = folder.Close()
		return nil, errOutboundFolderIsLink
	}
	return folder, nil
}

// regularFileNames lists the folder's regular files by name, and skips links, hard-linked files and other special files.
func regularFileNames(folder *os.Root) (names, skipped []string, err error) {
	entries, err := fs.ReadDir(folder.FS(), ".")
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read outbound attachments dir: %w", err)
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if info, err := folder.Lstat(entry.Name()); err != nil || !info.Mode().IsRegular() || isHardLinked(info) {
			skipped = append(skipped, entry.Name())
			continue
		}
		names = append(names, entry.Name())
	}
	return names, skipped, nil
}

// uploadRegularFile uploads the file called stored in folder under the given name.
func uploadRegularFile(
	ctx context.Context, client *clients.AgentsApiClient, folder *os.Root, stored, name string,
) (*clients.UploadAttachmentResponse, error) {
	file, size, err := openRegularFile(folder, stored)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	return uploadUpToLimit(ctx, client, name, file, size)
}

func openRegularFile(folder *os.Root, name string) (*os.File, int64, error) {
	checked, err := folder.Lstat(name)
	if err != nil {
		return nil, 0, err
	}
	if !checked.Mode().IsRegular() {
		return nil, 0, errNotRegularFile
	}
	file, err := openSameRegularFile(folder, name, checked)
	if err != nil {
		return nil, 0, err
	}
	opened, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, 0, err
	}
	return file, opened.Size(), nil
}

const maxOutboundFileBytes = 50 * 1024 * 1024

type fileTooLargeError struct {
	size int64
}

func (e *fileTooLargeError) Error() string {
	return fmt.Sprintf("it has %d bytes or more, and only files up to %d bytes are uploaded", e.size, maxOutboundFileBytes)
}

// uploadUpToLimit sends nothing for a file over the limit, also when it grows past the limit while it is read.
func uploadUpToLimit(ctx context.Context, client *clients.AgentsApiClient, name string, file io.Reader, size int64) (*clients.UploadAttachmentResponse, error) {
	if size > maxOutboundFileBytes {
		return nil, &fileTooLargeError{size: size}
	}
	return client.UploadAttachment(ctx, name, &readUpToLimit{file: file, left: maxOutboundFileBytes})
}

type readUpToLimit struct {
	file io.Reader
	left int64
}

func (r *readUpToLimit) Read(p []byte) (int, error) {
	if int64(len(p)) > r.left+1 {
		p = p[:r.left+1]
	}
	n, err := r.file.Read(p)
	r.left -= int64(n)
	if r.left < 0 {
		return 0, &fileTooLargeError{size: maxOutboundFileBytes + 1}
	}
	return n, err
}

// openSameRegularFile opens name only if it is still the regular file that was checked, so a link or a special
// file put in its place since then is not read, nor a file with more than one name. The root never follows a link
// out of the folder.
func openSameRegularFile(folder *os.Root, name string, checked os.FileInfo) (*os.File, error) {
	file, err := folder.OpenFile(name, os.O_RDONLY|openWithoutBlocking, 0)
	if err != nil {
		return nil, err
	}
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(checked, opened) {
		_ = file.Close()
		return nil, errNotRegularFile
	}
	if openedIsHardLinked(file, opened) {
		_ = file.Close()
		return nil, errHardLinked
	}
	return file, nil
}

// ClearOutboundAttachments removes all files, links and other entries but sub-folders from the outbound
// attachments directory for a job.
func ClearOutboundAttachments(jobID string) error {
	folder, _, err := openOutboundFolder(jobID)
	if err != nil {
		return err
	}
	defer func() { _ = folder.Close() }()
	return removeAllButFolders(folder)
}

// removeAllButFolders removes each entry but sub-folders relative to the opened folder, so it stays in that folder
// whatever is put in its place. Removing a link never touches what it points to.
func removeAllButFolders(folder *os.Root) error {
	entries, err := fs.ReadDir(folder.FS(), ".")
	if err != nil {
		return fmt.Errorf("failed to read outbound attachments dir: %w", err)
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if err := folder.Remove(entry.Name()); err != nil {
			log.Warn("\u26a0\ufe0f Failed to remove outbound attachment %s: %v", entry.Name(), err)
		}
	}

	return nil
}

// ExpandHomeDir expands the ~ character in a file path to the user's home directory
func ExpandHomeDir(path string) (string, error) {
	if !strings.HasPrefix(path, "~") {
		return path, nil
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}

	// Replace ~ with home directory
	if path == "~" {
		return homeDir, nil
	}
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(homeDir, path[2:]), nil
	}

	return path, nil
}

// expandArtifactLocation is where the backend's location is on this machine. It may name nairid's folder by its
// old or its new name.
func expandArtifactLocation(location string) (string, error) {
	expandedPath, err := ExpandHomeDir(location)
	if err != nil {
		return "", fmt.Errorf("failed to expand home directory in path %s: %w", location, err)
	}
	return env.InDefaultConfigDir(expandedPath)
}

// FetchArtifact downloads the attachment to be saved at location. With stdioOnly, it filters MCP
// downloads before remote credentials reach disk.
func FetchArtifact(
	client *clients.AgentsApiClient, attachmentID string, location string, stdioOnly bool,
) ([]byte, error) {
	expandedPath, err := expandArtifactLocation(location)
	if err != nil {
		return nil, err
	}

	// Fetch attachment using existing mechanism (returns base64-encoded content)
	attachmentResp, err := client.FetchAttachment(attachmentID)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch artifact attachment %s: %w", attachmentID, err)
	}

	// Validate base64 data is not empty
	if attachmentResp.Data == "" {
		return nil, fmt.Errorf("artifact attachment data is empty for ID %s", attachmentID)
	}

	// Decode base64 content
	content, err := base64.StdEncoding.DecodeString(attachmentResp.Data)
	if err != nil {
		return nil, fmt.Errorf("invalid base64 content in artifact attachment %s: %w", attachmentID, err)
	}

	// Check decoded content is not empty
	if len(content) == 0 {
		return nil, fmt.Errorf("decoded artifact content is empty for ID %s", attachmentID)
	}

	if stdioOnly && isMCPConfigPath(expandedPath) {
		content, err = stdioOnlyMCPConfig(content)
		if err != nil {
			return nil, fmt.Errorf("failed to drop remote servers from MCP config %s: %w", location, err)
		}
	}
	return content, nil
}

// StoreArtifact saves a downloaded artifact at location, expanding ~ to the user's home.
func StoreArtifact(location string, content []byte) error {
	expandedPath, err := expandArtifactLocation(location)
	if err != nil {
		return err
	}

	// Create parent directory if it doesn't exist
	dir := filepath.Dir(expandedPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create directory %s: %w", dir, err)
	}

	// Write content to file
	if err := os.WriteFile(expandedPath, content, 0644); err != nil {
		return fmt.Errorf("failed to write artifact file to %s: %w", expandedPath, err)
	}

	return nil
}

// Swapped out in tests: a privileged run can rename what mode bits forbid.
var renameStagedArtifact = os.Rename

// MoveStagedArtifact moves a downloaded artifact from staged to location, expanding ~ to the user's home.
func MoveStagedArtifact(staged, location string) error {
	expandedPath, err := expandArtifactLocation(location)
	if err != nil {
		return err
	}
	dir := filepath.Dir(expandedPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create directory %s: %w", dir, err)
	}
	if err := renameStagedArtifact(staged, expandedPath); err == nil {
		return nil
	}
	// A location on another filesystem than the staging folder gets a copy.
	content, err := os.ReadFile(staged)
	if err != nil {
		return fmt.Errorf("failed to read staged artifact %s: %w", staged, err)
	}
	return StoreArtifact(location, content)
}
