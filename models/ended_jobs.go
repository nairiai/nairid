package models

import (
	"fmt"
	"time"
)

// EndJob closes a job that a later message may continue. The clean-ups no longer see it, so its folder goes,
// and its session stays until ForgetEndedJobs. A job with no session has nothing to continue and is removed.
func (a *AppState) EndJob(jobID string) error {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	job, exists := a.jobs[jobID]
	if !exists {
		return nil
	}
	delete(a.jobs, jobID)
	if job.ClaudeSessionID != "" {
		ended := copyOfJob(job)
		ended.Status = JobStatusCompleted
		ended.LastMessage = ""
		ended.StartPayload = nil
		a.endedJobs[jobID] = &ended
	}
	if err := a.persistStateLocked(); err != nil {
		return fmt.Errorf("failed to persist state: %w", err)
	}
	return nil
}

// ReopenJob makes an ended job an open one again and reports whether there was one.
func (a *AppState) ReopenJob(jobID string) (bool, error) {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	ended, exists := a.endedJobs[jobID]
	if !exists {
		return false, nil
	}
	delete(a.endedJobs, jobID)
	if _, open := a.jobs[jobID]; !open {
		ended.UpdatedAt = time.Now() // or the next idle check ends it again before its message runs
		a.jobs[jobID] = ended
	}
	if err := a.persistStateLocked(); err != nil {
		return true, fmt.Errorf("failed to persist state: %w", err)
	}
	return true, nil
}

// KeptJobIDs is every job a message can still continue, open or ended, read at one moment.
func (a *AppState) KeptJobIDs() map[string]bool {
	a.mutex.RLock()
	defer a.mutex.RUnlock()
	jobIDs := make(map[string]bool, len(a.jobs)+len(a.endedJobs))
	for jobID := range a.jobs {
		jobIDs[jobID] = true
	}
	for jobID := range a.endedJobs {
		jobIDs[jobID] = true
	}
	return jobIDs
}

// ForgetEndedJobs drops the ended jobs last active before the given time and returns how many there were.
func (a *AppState) ForgetEndedJobs(lastActiveBefore time.Time) (int, error) {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	forgotten := 0
	for jobID, job := range a.endedJobs {
		if job.UpdatedAt.Before(lastActiveBefore) {
			delete(a.endedJobs, jobID)
			forgotten++
		}
	}
	if forgotten == 0 {
		return 0, nil
	}
	if err := a.persistStateLocked(); err != nil {
		return forgotten, fmt.Errorf("failed to persist state: %w", err)
	}
	return forgotten, nil
}
