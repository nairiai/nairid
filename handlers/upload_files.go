package handlers

import (
	"context"
	"fmt"

	"nairid/core/log"
	"nairid/models"
	"nairid/utils"
)

// handleUploadFiles uploads files for a Slack tool call that waits for them on the backend.
func (mh *MessageHandler) handleUploadFiles(msg models.BaseMessage) error {
	var payload models.UploadFilesPayload
	if err := unmarshalPayload(msg.Payload, &payload); err != nil {
		return fmt.Errorf("failed to unmarshal upload files payload: %w", err)
	}
	log.Info("📎 Uploading %d file(s) that job %s sends in its turn", len(payload.Files), payload.JobID)
	files, err := mh.uploadRequested(payload)
	if err != nil {
		// Still answered, or the agent waits for nothing.
		log.Warn("⚠️ Could not read the files of job %s: %v", payload.JobID, err)
		files = []models.UploadedFile{}
		for _, file := range payload.Files {
			files = append(files, models.UploadedFile{File: file, Error: "your attachments folder could not be read"})
		}
	}
	return mh.answerFileRequest(payload.RequestID, payload.JobID, files)
}

func (mh *MessageHandler) answerFileRequest(requestID, jobID string, files []models.UploadedFile) error {
	err := retrySlack(context.Background(), func(ctx context.Context) error {
		return mh.agentsApiClient.AnswerFileRequest(ctx, requestID, jobID, files)
	})
	if err != nil {
		return fmt.Errorf("failed to answer a request for files: %w", err)
	}
	return nil
}

func (mh *MessageHandler) uploadRequested(payload models.UploadFilesPayload) ([]models.UploadedFile, error) {
	if _, exists := mh.appState.GetJobData(payload.JobID); !exists {
		return nil, fmt.Errorf("the job is not here")
	}
	return utils.UploadRequestedFiles(context.Background(), mh.agentsApiClient, &mh.requestedFiles, payload)
}
