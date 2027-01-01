package handlers

import (
	"fmt"

	"nairid/core/log"
	"nairid/models"
	"nairid/utils"
)

// handleDownloadFiles puts files in a job's folder for a Slack tool call that waits for them on the backend.
func (mh *MessageHandler) handleDownloadFiles(msg models.BaseMessage) error {
	var payload models.DownloadFilesPayload
	if err := unmarshalPayload(msg.Payload, &payload); err != nil {
		return fmt.Errorf("failed to unmarshal download files payload: %w", err)
	}
	log.Info("📎 Downloading %d file(s) that job %s asked for in its turn", len(payload.AttachmentIDs), payload.JobID)
	_, known := mh.appState.GetJobData(payload.JobID)
	files := []models.UploadedFile{}
	for _, id := range payload.AttachmentIDs {
		file := models.UploadedFile{AttachmentID: id, Error: "the file could not be downloaded"}
		if !known {
			log.Warn("⚠️ Not downloading a file for job %s, which is not here", payload.JobID)
		} else if path, err := utils.FetchAndStoreAttachment(mh.agentsApiClient, id, utils.FetchedFilesSession(payload.JobID)); err != nil {
			log.Warn("⚠️ Could not download a file for job %s: %v", payload.JobID, err)
		} else {
			file = models.UploadedFile{AttachmentID: id, File: path}
		}
		files = append(files, file)
	}
	return mh.answerFileRequest(payload.RequestID, payload.JobID, files)
}
