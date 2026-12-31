package handlers

import (
	"fmt"
	"nairid/models"
	"strings"
)

const builtInPrompt = "You are nairid, a team's shared AI agent (nairi.ai). People write to you from Slack or Discord, and see only your reply, not your files or tools. " +
	"A [Sender: ...] line says who wrote a message. Help with Nairi itself: support@nairi.ai."

// oldNoCommitsLine ends the backend's default prompt for nairid versions without turn rules. The rules say when
// to commit, and it would contradict them.
const oldNoCommitsLine = "CRITICAL: Never create git commits or pull requests unless explicitly asked."

func withoutOldNoCommitsLine(prompt string) string {
	return strings.ReplaceAll(strings.ReplaceAll(prompt, "\n\n"+oldNoCommitsLine, ""), oldNoCommitsLine, "")
}

// GetClaudeSystemPrompt returns the system prompt of an agent whose backend sent none.
// workspacePath is optional - if provided, it overrides the repo path (used for worktrees)
// repos are the repos of a job laid out in a job folder, which workspacePath is then
func GetClaudeSystemPrompt(repoContext *models.RepositoryContext, workspacePath string, repos []models.JobRepo) string {
	return builtInPrompt + repositoryInformation(repoContext, workspacePath, repos)
}

// AppendRepoContext appends repository context information to a base prompt
func AppendRepoContext(base string, repoContext *models.RepositoryContext, workspacePath string, repos []models.JobRepo) string {
	return base + repositoryInformation(repoContext, workspacePath, repos)
}

// repositoryInformation says where the tool works: the repository, the job folder that holds each repository of
// a job with two or more, or no repository.
func repositoryInformation(repoContext *models.RepositoryContext, workspacePath string, repos []models.JobRepo) string {
	if repoContext == nil || !repoContext.IsRepoMode {
		return "\n\nThere is no repository in this job. Work in the current directory."
	}
	if len(repos) >= 2 {
		identifiers := make([]string, 0, len(repos))
		for _, repo := range repos {
			identifiers = append(identifiers, "github.com/"+repo.Repo)
		}
		last := len(identifiers) - 1
		return fmt.Sprintf("\n\nYou work on %s in %s, each in its own folder named owner/repo. Stay in that folder, whatever directory you start in.",
			strings.Join(identifiers[:last], ", ")+" and "+identifiers[last], workspacePath)
	}
	// Use workspacePath if provided (for worktrees), otherwise use main repo path
	effectivePath := repoContext.RepoPath
	if workspacePath != "" {
		effectivePath = workspacePath
	}
	return fmt.Sprintf("\n\nYou work on %s in %s. Stay in that folder, whatever directory you start in.",
		repoContext.RepositoryIdentifier, effectivePath)
}

// outboundAttachmentInstructions returns the outbound attachment prompt text for a given directory.
func outboundAttachmentInstructions(attachmentsDir string) string {
	return fmt.Sprintf("To send the user a file, save it in %s. It is delivered automatically, up to 50 MB per file.", attachmentsDir)
}

// AppendOutboundAttachmentInstructions appends instructions for outbound attachments to a system prompt
func AppendOutboundAttachmentInstructions(base string, attachmentsDir string) string {
	if attachmentsDir == "" {
		return base
	}

	return base + "\n\n" + outboundAttachmentInstructions(attachmentsDir)
}

// BuildOutboundAttachmentSystemPrompt returns a standalone system prompt for outbound attachments,
// used when continuing conversations (since --append-system-prompt is not persisted across --resume).
func BuildOutboundAttachmentSystemPrompt(attachmentsDir string) string {
	if attachmentsDir == "" {
		return ""
	}

	return outboundAttachmentInstructions(attachmentsDir)
}
