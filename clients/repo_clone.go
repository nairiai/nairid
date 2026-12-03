package clients

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// RepoCloneTimeout bounds the clone of one of an agent's extra repos. A var so tests can shorten it.
var RepoCloneTimeout = 10 * time.Minute

// gitHubLoginHelper gives git the login the home repo's address holds today, x-access-token and GH_TOKEN, read
// from git's own env when git asks for github.com. It holds no login, so the config it is saved in holds none.
const gitHubLoginHelper = `!f() { if [ "$1" = get ] && [ -n "$GH_TOKEN" ]; then ` +
	`printf 'username=x-access-token\npassword=%s\n' "$GH_TOKEN"; fi; }; f`

// cloneScript runs as the agent user. $1 is a folder with no link in its path, $2 the name the clone is made
// under, $3 the repo's folder name, $4 the address, $5 gitHubLoginHelper. The login comes as the first line of
// stdin and goes into git's env only. A half-made clone left under $2 is made again, and $3 is taken only by
// a whole clone, never over anything that is there.
const cloneScript = `cd -P -- "$1" || exit 1
if [ "$(pwd -P)" != "$1" ]; then echo "$1 is now reached through a link" >&2; exit 1; fi
IFS= read -r login
rm -rf -- "./$2" || exit 1
GH_TOKEN="$login" git -c core.hooksPath=/dev/null clone --quiet \
  --config credential.helper= --config "credential.https://github.com.helper=$5" -- "$4" "./$2" || exit 1
if [ -e "./$3" ] || [ -L "./$3" ]; then rm -rf -- "./$2"; echo "$3 is there already" >&2; exit 1; fi
mv -- "./$2" "./$3"`

// listFoldersScript runs as the agent user and lists the entries of $1, a folder with no link in its path.
// Folders end with a slash.
const listFoldersScript = `cd -P -- "$1" || exit 1
if [ "$(pwd -P)" != "$1" ]; then echo "$1 is now reached through a link" >&2; exit 1; fi
ls -Ap`

// newCloneCommand runs name as the agent user with no env but PATH and what every repo command gets: HOME, the
// proxy, prompts off, safe.directory and nairid's identity. So no login is in its command line.
func newCloneCommand(ctx context.Context, name string, args ...string) (*exec.Cmd, error) {
	execUser := AgentExecUser()
	if execUser == "" {
		return nil, errors.New("nairid clones a repo only as the agent user, and none is set")
	}
	return newAgentUserCommand(ctx, execUser, []string{"PATH=" + os.Getenv("PATH")}, nil, name, args...), nil
}

// checkNamesIn refuses a dir that is not clean and absolute, and a name that is not one name in it.
func checkNamesIn(dir string, names ...string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return fmt.Errorf("refusing %q: not a clean absolute folder", dir)
	}
	for _, name := range names {
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			return fmt.Errorf("refusing %q: not one name in %s", name, dir)
		}
	}
	return nil
}

// CloneRepoAsAgentUser clones address into dir/name as the agent user, through dir/tempName, so that name
// appears only with a whole clone and never replaces anything. dir must have no link in its path. GH_TOKEN
// from nairid's env reaches git through stdin, never an argument, and the clone saves the address and
// gitHubLoginHelper, no login. No hook runs during the clone.
func CloneRepoAsAgentUser(dir, tempName, name, address string) error {
	if err := checkNamesIn(dir, tempName, name); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), RepoCloneTimeout)
	defer cancel()
	cmd, err := newCloneCommand(ctx, "sh", "-c", cloneScript, "sh", dir, tempName, name, address, gitHubLoginHelper)
	if err != nil {
		return err
	}
	cmd.Stdin = strings.NewReader(os.Getenv("GH_TOKEN") + "\n")
	configureFetchProcessGroup(cmd, FetchOriginWaitDelay)
	output, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("the clone timed out after %s", RepoCloneTimeout)
	}
	if err != nil {
		return fmt.Errorf("the clone failed: %w: %s", err, RedactURLCredentials(strings.TrimSpace(string(output))))
	}
	return nil
}

// IsCloneOf says whether dir is the top folder of a clone whose origin is saved as address. It looks as the
// agent user, with the look's switches, and with no login. dir must have no link in its path.
func IsCloneOf(dir, address string) (bool, error) {
	top, err := cloneLookGit(dir, "rev-parse", "--show-toplevel")
	if err != nil || filepath.Clean(filepath.FromSlash(top)) != dir {
		return false, err
	}
	origin, err := cloneLookGit(dir, "config", "--get", "remote.origin.url")
	return err == nil && origin == address, err
}

func cloneLookGit(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), RepoLookTimeout)
	defer cancel()
	cmd, err := newCloneCommand(ctx, "git", append(append(slices.Clone(lookGitArgs), "-C", dir), args...)...)
	if err != nil {
		return "", err
	}
	configureFetchProcessGroup(cmd, FetchOriginWaitDelay)
	output, err := cmd.Output()
	return strings.TrimSuffix(string(output), "\n"), err
}

// ListRepoFolders lists the names of the folders in dir, as the agent user. Links are left out. dir must have
// no link in its path.
func ListRepoFolders(dir string) ([]string, error) {
	if err := checkNamesIn(dir); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), RepoLookTimeout)
	defer cancel()
	cmd, err := newCloneCommand(ctx, "sh", "-c", listFoldersScript, "sh", dir)
	if err != nil {
		return nil, err
	}
	configureFetchProcessGroup(cmd, FetchOriginWaitDelay)
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to list %s: %w", dir, err)
	}
	var folders []string
	for _, entry := range strings.Split(string(output), "\n") {
		if folder, isFolder := strings.CutSuffix(entry, "/"); isFolder && folder != "" {
			folders = append(folders, folder)
		}
	}
	return folders, nil
}
