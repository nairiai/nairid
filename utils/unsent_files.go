package utils

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"nairid/clients"
	"nairid/models"
)

const (
	// maxUnsentBytes caps what all replies together keep on disk while the backend can't be reached.
	maxUnsentBytes = 4 * maxOutboundFileBytes
	// A turn stores its files just before its reply, so only an older folder without a reply is a leftover.
	leftoverAge = time.Hour
)

var errUnsentFilesFull = errors.New("too many files are already waiting for their upload")

// UnsentFiles keeps the files of replies whose upload failed, in one folder per reply that only nairid can read.
type UnsentFiles struct {
	dir    string
	client *clients.AgentsApiClient
}

func NewUnsentFiles(dir string, client *clients.AgentsApiClient) *UnsentFiles {
	return &UnsentFiles{dir: dir, client: client}
}

// keep copies the file called name from folder, and leaves nothing behind when it fails.
func (u *UnsentFiles) keep(folder *os.Root, name, replyID string, number int) (models.UnsentFile, error) {
	file, size, err := openRegularFile(folder, name)
	if err != nil {
		return models.UnsentFile{}, err
	}
	defer func() { _ = file.Close() }()
	used, err := u.usedBytes()
	if err != nil {
		return models.UnsentFile{}, err
	}
	if used+size > maxUnsentBytes {
		return models.UnsentFile{}, errUnsentFilesFull
	}

	replyDir, err := u.replyDir(replyID)
	if err != nil {
		return models.UnsentFile{}, err
	}
	if err := os.MkdirAll(replyDir, 0700); err != nil {
		return models.UnsentFile{}, fmt.Errorf("failed to create %s: %w", replyDir, err)
	}
	kept := models.UnsentFile{Name: name, StoredAs: strconv.Itoa(number)}
	path := filepath.Join(replyDir, kept.StoredAs)
	if err := writeSynced(path, &readUpToLimit{file: file, left: maxOutboundFileBytes}); err != nil {
		_ = os.Remove(path)
		return models.UnsentFile{}, fmt.Errorf("failed to keep %s: %w", name, err)
	}
	return kept, nil
}

func writeSynced(path string, content io.Reader) error {
	target, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(target, content)
	return errors.Join(err, target.Sync(), target.Close())
}

func (u *UnsentFiles) usedBytes() (int64, error) {
	var used int64
	err := filepath.WalkDir(u.dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		used += info.Size()
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return used, nil // no folder yet, or a reply was delivered meanwhile
	}
	return used, err
}

// Upload returns the attachment ID the backend gave the file.
func (u *UnsentFiles) Upload(replyID string, file models.UnsentFile) (string, error) {
	replyDir, err := u.replyDir(replyID)
	if err != nil {
		return "", err
	}
	folder, err := os.OpenRoot(replyDir)
	if err != nil {
		return "", err
	}
	defer func() { _ = folder.Close() }()
	resp, err := uploadRegularFile(context.Background(), u.client, folder, file.StoredAs, file.Name)
	if err != nil {
		return "", err
	}
	return resp.AttachmentID, nil
}

// Remove deletes a reply's files.
func (u *UnsentFiles) Remove(replyID string) error {
	replyDir, err := u.replyDir(replyID)
	if err != nil {
		return err
	}
	return os.RemoveAll(replyDir)
}

// RemoveLeftovers deletes the files a crash left without a reply.
func (u *UnsentFiles) RemoveLeftovers(waiting func(replyID string) bool) error {
	entries, err := os.ReadDir(u.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var failures []error
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || waiting(entry.Name()) || time.Since(info.ModTime()) < leftoverAge {
			continue
		}
		failures = append(failures, os.RemoveAll(filepath.Join(u.dir, entry.Name())))
	}
	return errors.Join(failures...)
}

func (u *UnsentFiles) replyDir(replyID string) (string, error) {
	if replyID == "." || !filepath.IsLocal(replyID) || filepath.Base(replyID) != replyID {
		return "", fmt.Errorf("reply ID %q can't be used as a folder name", replyID)
	}
	return filepath.Join(u.dir, replyID), nil
}

// UploadCanSucceedLater reports whether the same upload may work on another try: the backend gave no answer,
// or a 408, 429 or 5xx.
func UploadCanSucceedLater(err error) bool {
	var refused *clients.StatusError
	if errors.As(err, &refused) {
		return refused.Code == http.StatusRequestTimeout || refused.Transient()
	}
	return errors.Is(err, clients.ErrRequestFailed)
}

// MissingFileNote is the line a reply gets for a file that could not be attached.
func MissingFileNote(name string, err error) string {
	reason := "the file could not be read"
	var tooLarge *fileTooLargeError
	var refused *clients.StatusError
	switch {
	case errors.As(err, &tooLarge):
		reason = fmt.Sprintf("it is over the limit of %d MB", maxOutboundFileBytes>>20)
	case errors.Is(err, errUnsentFilesFull):
		reason = errUnsentFilesFull.Error()
	case UploadCanSucceedLater(err):
		reason = "the upload kept failing"
	case errors.As(err, &refused):
		reason = fmt.Sprintf("the upload was refused with status %d", refused.Code)
	}
	return fmt.Sprintf("\n\n⚠️ I could not attach %q: %s.", name, reason)
}
