package usecases

import (
	"context"
	"errors"
	"time"

	"nairid/clients"
	"nairid/core/log"
)

// LookOnlyTurn is what a look-only turn did that a look-only job must not do.
type LookOnlyTurn struct {
	clients.LookOnlyChanges
	OpenedPR bool
}

// MarkFolder notes where dir ("" for the repository itself) stands before a look-only turn, with git
// reads only.
func (g *GitUseCase) MarkFolder(dir string) (clients.FolderMark, error) {
	return g.gitClient.MarkFolder(g.folder(dir))
}

// WhatALookOnlyTurnDid compares dir with mark. GitHub, or GitLab for a home repo there, is asked once for a PR
// opened in the turn, and only when git shows a push: in this turn, or earlier from the branch the folder is on.
func (g *GitUseCase) WhatALookOnlyTurnDid(dir string, mark clients.FolderMark) (LookOnlyTurn, error) {
	dir = g.folder(dir)
	changes, err := g.gitClient.ChangesSince(dir, mark)
	if err != nil {
		return LookOnlyTurn{}, err
	}
	turn := LookOnlyTurn{LookOnlyChanges: changes}
	branch := ""
	if len(changes.Pushed) > 0 {
		branch = changes.Pushed[0]
	} else if current := g.gitClient.CurrentBranchIn(dir); current != "" && g.gitClient.PushedEarlier(dir, current) {
		branch = current
	}
	if branch == "" {
		return turn, nil
	}
	pullRequest, err := g.OpenPullRequestOfBranchOn(context.Background(), dir, g.homeRepo, branch)
	if errors.Is(err, ErrGitLabNotAsked) {
		return turn, nil
	}
	if err != nil {
		log.Warn("⚠️ Failed to look up the open PR of %s after a look-only turn: %v", branch, err)
		return turn, nil
	}
	turn.OpenedPR = pullRequest != nil && !pullRequest.CreatedAt.Before(mark.At.Truncate(time.Second))
	return turn, nil
}
