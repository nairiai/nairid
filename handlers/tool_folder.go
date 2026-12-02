package handlers

import "nairid/models"

// jobFolder is where a job works: its worktree, or with one job at a time the repository itself.
// An agent with no repository has none, and its tool starts where nairid was started.
func jobFolder(worktreePath string, repoContext *models.RepositoryContext) string {
	if worktreePath != "" || !repoContext.IsRepoMode {
		return worktreePath
	}
	return repoContext.RepoPath
}

// Claude Code and OpenCode keep their sessions per folder, so a job an older version began stays
// where that version started the tool. Every other job starts in the job's folder on every turn.
func (mh *MessageHandler) folderForFollowUp(job *models.JobData, repoContext *models.RepositoryContext) string {
	switch mh.claudeService.AgentName() {
	case "claude", "opencode":
		if !job.SessionInJobFolder {
			return job.WorktreePath
		}
	}
	return jobFolder(job.WorktreePath, repoContext)
}
