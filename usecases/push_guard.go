package usecases

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"nairid/clients"
	"nairid/core/log"
	"nairid/utils"
)

// pushGuardMarker is the hook's second line. nairid only ever replaces a pre-push hook that has it.
const pushGuardMarker = "# nairid pre-push guard"

// pushGuardHook reads the default branch when it runs: it asks the remote, for at most 10 seconds, and also
// takes the remote's HEAD as the clone knows it, so a push to either is refused. When neither is known it
// lets the push through.
const pushGuardHook = "#!/bin/sh\n" + pushGuardMarker + `
# nairid writes this file and only ever replaces it. It refuses a push to the default branch, and a
# delete of it, from a coding tool that nairid started. A person who pushes from here is not stopped.
[ -n "${` + clients.PushGuardVariable + `:-}" ] || exit 0
known_default=$(git symbolic-ref --quiet "refs/remotes/$1/HEAD" 2>/dev/null)
known_default=${known_default#"refs/remotes/$1/"}
ask_remote() {
	GIT_TERMINAL_PROMPT=0 git ls-remote --symref -- "$1" HEAD </dev/null 2>/dev/null &
	asking=$!
	(sleep 10 && kill "$asking") </dev/null >/dev/null 2>&1 &
	watchdog=$!
	wait "$asking"
	kill "$watchdog" 2>/dev/null
}
remote_default=$(ask_remote "$1" | sed -n 's|^ref: refs/heads/\(.*\)[[:space:]]HEAD$|\1|p')
while read -r local_ref local_oid remote_ref remote_oid; do
	for default_branch in "$remote_default" "$known_default"; do
		if [ -n "$default_branch" ] && [ "$remote_ref" = "refs/heads/$default_branch" ]; then
			printf 'nairid refused this push: %s is the default branch of this repository.\n' "$default_branch" >&2
			echo "Push your work to a branch of its own and open a pull request." >&2
			exit 1
		fi
	done
done
exit 0
`

// pushGuardWarnings holds each repo and reason this process has already warned about.
var (
	pushGuardWarnings sync.Map
	warnNoPushGuard   = log.Warn
)

// InstallPushGuard writes nairid's pre-push hook into the repo, for an agent with a repo. A repo
// with its own pre-push hook, a core.hooksPath at any level, a linked hooks folder or Git LFS gets
// none, and nairid logs a warning once.
func (g *GitUseCase) InstallPushGuard() {
	repoContext := g.appState.GetRepositoryContext()
	if !repoContext.IsRepoMode {
		return
	}
	_ = installPushGuardIn(g.gitClient, repoContext.RepoPath)
}

// installPushGuardIn does what InstallPushGuard does for the clone at repoPath, whose git client is git. The
// worktrees of a clone run its hooks. It gives why the clone has no hook.
func installPushGuardIn(git *clients.GitClient, repoPath string) error {
	if !clients.IsRepoMode() {
		return nil
	}
	err := installPushGuard(git, repoPath)
	if err == nil {
		return nil
	}
	if _, warned := pushGuardWarnings.LoadOrStore(repoPath+"\n"+err.Error(), true); !warned {
		warnNoPushGuard("⚠️ No pre-push hook against pushes to the default branch: %v", err)
	}
	return err
}

func installPushGuard(git *clients.GitClient, repoPath string) error {
	hooksPath, isSet, err := git.HooksPathSetting()
	if err != nil {
		return err
	}
	if isSet {
		return fmt.Errorf("git's core.hooksPath is set to %q", hooksPath)
	}
	hooksDir, err := git.HooksDir()
	if err != nil {
		return err
	}
	if hooksDir != ".git/hooks" {
		return fmt.Errorf("git runs this repository's hooks from %s, not from its own .git folder", hooksDir)
	}

	dir := filepath.Join(repoPath, ".git", "hooks")
	dirInfo, err := os.Lstat(dir)
	hasDir := err == nil
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case !dirInfo.IsDir():
		return fmt.Errorf("the repository's hooks folder %s is a link or not a folder", dir)
	}

	hookPath := filepath.Join(dir, "pre-push")
	content, hasHook, err := readPrePushHook(repoPath, hookPath)
	if err != nil {
		return err
	}
	if hasHook && !isPushGuard(content) {
		return fmt.Errorf("the repository has its own pre-push hook, %s", hookPath)
	}

	usesLFS, err := usesGitLFS(git, repoPath)
	if err != nil {
		return err
	}
	if usesLFS {
		if hasHook {
			if err := clients.RemoveRepoFile(hookPath); err != nil {
				return fmt.Errorf("failed to remove %s: %w", hookPath, err)
			}
			log.Info("🗑️ Removed nairid's pre-push hook so that Git LFS can install its own: %s", hookPath)
		}
		return errors.New("the repository uses Git LFS, which needs a pre-push hook of its own")
	}

	if hasHook && string(content) == pushGuardHook {
		return nil
	}
	if !hasDir {
		if err := clients.MakeRepoDir(dir); err != nil {
			return err
		}
	}
	if err := utils.ReplaceRepoFile(hookPath, []byte(pushGuardHook), 0o755); err != nil {
		return fmt.Errorf("failed to write %s: %w", hookPath, err)
	}
	log.Info("🛡️ Wrote nairid's pre-push hook, which stops a plain push by the agent to the default branch: %s", hookPath)
	return nil
}

// readPrePushHook reads the repo's pre-push hook. A link, or anything else that is not a plain file,
// is the repository's own.
func readPrePushHook(repoPath, hookPath string) (content []byte, exists bool, err error) {
	info, err := os.Lstat(hookPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("the repository has its own pre-push hook, %s", hookPath)
	}
	content, err = clients.ReadRepoFile(repoPath, filepath.Join(".git", "hooks", "pre-push"))
	if err != nil {
		return nil, false, fmt.Errorf("failed to read %s: %w", hookPath, err)
	}
	return content, true, nil
}

// usesGitLFS: a tracked .gitattributes names the LFS filter, even before git-lfs is installed here,
// or git-lfs keeps its data in this clone's .git/lfs.
func usesGitLFS(git *clients.GitClient, repoPath string) (bool, error) {
	_, err := os.Lstat(filepath.Join(repoPath, ".git", "lfs"))
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	return git.AttributesNameGitLFS()
}

func isPushGuard(content []byte) bool {
	_, rest, _ := strings.Cut(string(content), "\n")
	return strings.HasPrefix(rest, pushGuardMarker+"\n")
}
