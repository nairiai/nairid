package usecases

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"nairid/clients"
	"nairid/core/log"
	"nairid/utils"
)

// pushGuardMarker is the hook's second line. nairid only ever replaces a pre-push hook that has it.
const pushGuardMarker = "# nairid pre-push guard"

// pushGuardHook reads the default branch when it runs: the remote's HEAD as the clone knows it, else
// as the remote says. When neither is known it lets the push through.
const pushGuardHook = "#!/bin/sh\n" + pushGuardMarker + `
# nairid writes this file and only ever replaces it. It refuses a push to the default branch, and a
# delete of it, from a coding tool that nairid started. A person who pushes from here is not stopped.
[ -n "${` + clients.PushGuardVariable + `:-}" ] || exit 0
default_branch=$(git symbolic-ref --quiet "refs/remotes/$1/HEAD" 2>/dev/null)
default_branch=${default_branch#"refs/remotes/$1/"}
if [ -z "$default_branch" ]; then
	default_branch=$(git ls-remote --symref "$1" HEAD </dev/null 2>/dev/null |
		sed -n 's|^ref: refs/heads/\(.*\)[[:space:]]HEAD$|\1|p')
fi
[ -n "$default_branch" ] || exit 0
while read -r local_ref local_oid remote_ref remote_oid; do
	if [ "$remote_ref" = "refs/heads/$default_branch" ]; then
		printf 'nairid refused this push: %s is the default branch of this repository.\n' "$default_branch" >&2
		echo "Push your work to a branch of its own and open a pull request." >&2
		echo "(This check is nairid's pre-push hook in .git/hooks.)" >&2
		exit 1
	fi
done
exit 0
`

// InstallPushGuard writes nairid's pre-push hook into the repo, for an agent with a repo. A repo
// with its own pre-push hook, or a core.hooksPath at any level, gets none, and nairid logs a warning.
func (g *GitUseCase) InstallPushGuard() {
	repoContext := g.appState.GetRepositoryContext()
	if !repoContext.IsRepoMode || !clients.IsRepoMode() {
		return
	}
	if err := g.installPushGuard(repoContext.RepoPath); err != nil {
		log.Warn("⚠️ No pre-push hook against pushes to the default branch: %v", err)
	}
}

func (g *GitUseCase) installPushGuard(repoPath string) error {
	hooksPath, isSet, err := g.gitClient.HooksPathSetting()
	if err != nil {
		return err
	}
	if isSet {
		return fmt.Errorf("git's core.hooksPath is set to %q", hooksPath)
	}
	hooksDir, err := g.gitClient.HooksDir()
	if err != nil {
		return err
	}
	if hooksDir != ".git/hooks" {
		return fmt.Errorf("git runs this repository's hooks from %s, not from its own .git folder", hooksDir)
	}

	dir := filepath.Join(repoPath, ".git", "hooks")
	hookPath := filepath.Join(dir, "pre-push")
	info, err := os.Lstat(hookPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := clients.MakeRepoDir(dir); err != nil {
			return err
		}
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		return fmt.Errorf("the repository has its own pre-push hook, %s", hookPath)
	default:
		content, err := clients.ReadRepoFile(repoPath, filepath.Join(".git", "hooks", "pre-push"))
		if err != nil {
			return fmt.Errorf("failed to read %s: %w", hookPath, err)
		}
		if string(content) == pushGuardHook {
			return nil
		}
		if !isPushGuard(content) {
			return fmt.Errorf("the repository has its own pre-push hook, %s", hookPath)
		}
	}

	if err := utils.ReplaceRepoFile(hookPath, []byte(pushGuardHook), 0o755); err != nil {
		return fmt.Errorf("failed to write %s: %w", hookPath, err)
	}
	log.Info("🛡️ Wrote nairid's pre-push hook, which refuses an agent's push to the default branch: %s", hookPath)
	return nil
}

func isPushGuard(content []byte) bool {
	_, rest, _ := strings.Cut(string(content), "\n")
	return strings.HasPrefix(rest, pushGuardMarker+"\n")
}
