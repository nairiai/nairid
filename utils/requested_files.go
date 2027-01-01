package utils

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"nairid/clients"
	"nairid/core/log"
	"nairid/models"
)

// RequestedFiles remembers the files of running turns that the backend asked for, as they were saved then. Such a
// file went where the agent sent it, so it is no answer to the people in the agent's own thread.
type RequestedFiles struct {
	mu   sync.Mutex
	jobs map[string]map[string]time.Time
}

func (r *RequestedFiles) add(jobID, name string, saved time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.jobs == nil {
		r.jobs = map[string]map[string]time.Time{}
	}
	if r.jobs[jobID] == nil {
		r.jobs[jobID] = map[string]time.Time{}
	}
	r.jobs[jobID][name] = saved
}

func (r *RequestedFiles) has(jobID, name string, saved time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	known, ok := r.jobs[jobID][name]
	return ok && !saved.After(known)
}

// Forget is for the end of a turn, which empties the job's folder.
func (r *RequestedFiles) Forget(jobID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.jobs, jobID)
}

var errNotInOutboundFolder = errors.New("the file is not in the outbound attachments folder")

// UploadRequestedFiles uploads files of a job's outbound folder in the middle of its turn. They stay in the folder.
func UploadRequestedFiles(
	ctx context.Context, client *clients.AgentsApiClient, requested *RequestedFiles, request models.UploadFilesPayload,
) ([]models.UploadedFile, error) {
	jobID, files := request.JobID, request.Files
	folder, dir, err := openOutboundFolder(jobID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = folder.Close() }()

	if size := totalSize(folder, dir, files); size > request.MaxBytes {
		return refusedFiles(files, fmt.Sprintf("the files have %d MB together and only %d MB can be sent during a turn. "+
			"Leave them in your attachments folder: they are posted in your own thread when your turn ends",
			(size+1<<20-1)>>20, request.MaxBytes>>20)), nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(request.TimeoutMs)*time.Millisecond)
	defer cancel()
	answers := make([]models.UploadedFile, 0, len(files))
	for _, file := range files {
		answer := models.UploadedFile{File: file}
		answer.AttachmentID, err = uploadRequestedFile(ctx, client, requested, folder, dir, jobID, file)
		if err != nil {
			log.Warn("⚠️ Could not upload a file that job %s sends in its turn: %v", jobID, err)
			answer.Error = requestedFileError(err)
		}
		answers = append(answers, answer)
	}
	return answers, nil
}

// totalSize leaves out files that can't be read, as each of those gets its own answer.
func totalSize(folder *os.Root, dir string, files []string) (size int64) {
	for _, file := range files {
		if name, err := nameInFolder(dir, file); err == nil {
			if info, err := folder.Lstat(name); err == nil && info.Mode().IsRegular() {
				size += info.Size()
			}
		}
	}
	return size
}

func refusedFiles(files []string, reason string) []models.UploadedFile {
	return []models.UploadedFile{{File: files[0], Error: reason}}
}

func uploadRequestedFile(
	ctx context.Context, client *clients.AgentsApiClient, requested *RequestedFiles, folder *os.Root, dir, jobID, file string,
) (string, error) {
	name, err := nameInFolder(dir, file)
	if err != nil {
		return "", err
	}
	// Read before the upload, so a file the agent changes during it counts as new.
	info, err := folder.Lstat(name)
	if err != nil {
		return "", err
	}
	if info.Mode().IsRegular() && info.Size() == 0 {
		return "", errEmptyFile
	}
	uploaded, err := uploadRegularFile(ctx, client, folder, name, name)
	if err != nil {
		return "", err
	}
	requested.add(jobID, name, savedAt(info))
	return uploaded.AttachmentID, nil
}

var errEmptyFile = errors.New("the file is empty")

// nameInFolder takes a name, or a path to a file directly in dir. The folder has older names that are links to it.
func nameInFolder(dir, file string) (string, error) {
	if !filepath.IsAbs(file) {
		if name := filepath.Clean(file); isFileName(name) {
			return name, nil
		}
		return "", errNotInOutboundFolder
	}
	parent, name := filepath.Split(filepath.Clean(file))
	given, err := os.Stat(parent)
	if err != nil {
		return "", errNotInOutboundFolder
	}
	own, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("failed to read outbound attachments dir: %w", err)
	}
	if !os.SameFile(given, own) || !isFileName(name) {
		return "", errNotInOutboundFolder
	}
	return name, nil
}

func requestedFileError(err error) string {
	var tooLarge *fileTooLargeError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "uploading it took too long and was stopped. Leave it in your attachments folder: it is posted in your " +
			"own thread when your turn ends"
	case errors.Is(err, errNotInOutboundFolder):
		return "it is not directly in your attachments folder"
	case errors.Is(err, fs.ErrNotExist):
		return "there is no such file in your attachments folder"
	case errors.Is(err, errEmptyFile):
		return "it is empty"
	case errors.Is(err, errNotRegularFile), errors.Is(err, errHardLinked):
		return "it is a link or not a regular file; save a copy of it instead"
	case errors.As(err, &tooLarge):
		return fmt.Sprintf("it is larger than %d MB", maxOutboundFileBytes/1024/1024)
	default:
		return "it could not be uploaded to Nairi"
	}
}
