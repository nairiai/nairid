package handlers

import (
	"nairid/clients"
	"nairid/core/log"
	"nairid/models"
	"nairid/usecases"
)

const lookOnlyWarningStart = "This is a look-only job, but the agent"

// markLookOnlyFolder notes, right before a look-only turn, where its folder stands.
func (mh *MessageHandler) markLookOnlyFolder(jobID string, mode models.AgentMode, dir string) {
	mh.lookOnlyMarks.Delete(jobID)
	if mode != models.AgentModeAsk || !mh.appState.GetRepositoryContext().IsRepoMode {
		return
	}
	mark, err := mh.gitUseCase.MarkFolder(dir)
	if err != nil {
		log.Warn("⚠️ Failed to note the folder of look-only job %s; its turn is not checked: %v", jobID, err)
		return
	}
	mh.lookOnlyMarks.Store(jobID, mark)
}

// warnAboutLookOnlyChanges tells the thread, once, when the look-only turn made a commit, pushed or
// opened a PR. Nothing is undone.
func (mh *MessageHandler) warnAboutLookOnlyChanges(job models.JobData, processedMessageID string) {
	mark, noted := mh.lookOnlyMarks.LoadAndDelete(job.JobID)
	if !noted {
		return
	}
	turn, err := mh.gitUseCase.WhatALookOnlyTurnDid(job.WorktreePath, mark.(clients.FolderMark))
	if err != nil {
		log.Warn("⚠️ Failed to check what look-only job %s did: %v", job.JobID, err)
		return
	}
	if text := lookOnlyWarning(turn); text != "" {
		log.Warn("⚠️ Look-only job %s: %s", job.JobID, text)
		mh.sendNotice(text, processedMessageID, job.JobID)
	}
}

func lookOnlyWarning(turn usecases.LookOnlyTurn) string {
	var did string
	switch {
	case turn.Committed:
		did = " made a commit"
		if turn.CommitBranch != "" {
			did += " on " + branchPhrase(turn.CommitBranch)
		}
		if len(turn.Pushed) > 0 {
			did += " and pushed it"
		}
	case len(turn.Pushed) > 0:
		did = " pushed " + branchPhrase(turn.Pushed[0])
	case !turn.OpenedPR:
		return ""
	}
	if turn.OpenedPR {
		if did != "" {
			did += " and"
		}
		did += " opened a pull request"
	}
	return lookOnlyWarningStart + did + "."
}

// branchPhrase names a branch in a thread: "branch <name>" for a plain git name, "another branch" otherwise.
func branchPhrase(branch string) string {
	if textSafeBranch(branch) == branch {
		return "branch " + branch
	}
	return "another branch"
}
