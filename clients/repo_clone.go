package clients

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// RepoCloneTimeout bounds the clone of one of an agent's extra repos. The script that clones, run as the agent
// user, stops its own clone then: a kill from nairid's user cannot reach the agent user's processes. A var so
// tests can shorten it.
var RepoCloneTimeout = 10 * time.Minute

// RepoCloneGrace is how much longer nairid waits for that script before it gives up on it. A var for tests.
var RepoCloneGrace = time.Minute

// maxCloneOutput is how much of the end of the output of a clone goes into its error.
const maxCloneOutput = 2048

// gitHubLoginHelper gives git the login the home repo's address holds today, x-access-token and GH_TOKEN, read
// from git's own env when git asks for github.com. It holds no login, so the config it is saved in holds none.
const gitHubLoginHelper = `!f() { if [ "$1" = get ] && [ -n "$GH_TOKEN" ]; then ` +
	`printf 'username=x-access-token\npassword=%s\n' "$GH_TOKEN"; fi; }; f`

// cloneScript runs as the agent user. $1 is a folder with no link in its path, $2 the name the clone is made
// under, $3 the repo's folder name, $4 the address, $5 gitHubLoginHelper, $6 the seconds the clone may take and
// $7 the disk's used percent at which it stops. Stdin holds the login, which goes into git's env only, then
// cloneNetworkEnv entries, one a line, up to an empty line, so a proxy's password is in no command line. A
// watch stops the clone and all it started at either limit, and the clone under $2 is removed. The watch ends
// by itself a second after the clone. bash reports a job a signal ended, with its text: that report is dropped.
// $3 is taken only by a whole clone, never over anything that is there, and must hold the clone afterwards.
const cloneScript = `cd -P -- "$1" || exit 1
if [ "$(pwd -P)" != "$1" ]; then echo "$1 is now reached through a link" >&2; exit 1; fi
IFS= read -r login
while IFS= read -r entry && [ -n "$entry" ]; do export "$entry"; done
rm -rf -- "./$2" || exit 1
GH_TOKEN="$login" git -c core.hooksPath=/dev/null clone --quiet \
  --config credential.helper= --config "credential.https://github.com.helper=$5" -- "$4" "./$2" &
clone=$!
login=
disk_used() {
  set -f
  set -- $(df -P . 2>/dev/null)
  case "${10}${11}" in ''|*[!0-9]*) return 1;; esac
  [ $((${10} + ${11})) -gt 0 ] || return 1
  echo $(((${10} * 100 + ${10} + ${11} - 1) / (${10} + ${11})))
}
stop() {
  kill -STOP "$1" 2>/dev/null
  for child in $(pgrep -P "$1"); do stop "$child"; done
  kill -KILL "$1" 2>/dev/null
}
(
  started=$(date +%s)
  while sleep 1 && kill -0 "$clone" 2>/dev/null; do
    if [ $(($(date +%s) - started)) -ge "$6" ]; then why="it took more than $6 seconds"
    elif used=$(disk_used) && [ "$used" -ge "$7" ]; then why="the disk is $used% full"
    else continue
    fi
    echo "Stopped the clone: $why" >&2
    stop "$clone"
    exit
  done
) &
watch=$!
wait "$clone" 2>/dev/null
cloned=$?
wait "$watch"
if [ "$cloned" -ne 0 ]; then rm -rf -- "./$2"; exit 1; fi
if [ -e "./$3" ] || [ -L "./$3" ]; then rm -rf -- "./$2"; echo "$3 is there already" >&2; exit 1; fi
mv -- "./$2" "./$3" || exit 1
if [ -L "./$3" ] || [ ! -d "./$3/.git" ] || [ -e "./$3/$2" ] || [ -L "./$3/$2" ]; then
  echo "$3 does not hold the clone after the move. Nothing more is changed" >&2; exit 1
fi`

// removeLeftoverScript runs as the agent user and removes $2, the name a clone is made under, in $1, a folder
// with no link in its path.
const removeLeftoverScript = `cd -P -- "$1" || exit 1
if [ "$(pwd -P)" != "$1" ]; then echo "$1 is now reached through a link" >&2; exit 1; fi
rm -rf -- "./$2"`

// listFoldersScript runs as the agent user and lists the entries of $1, a folder with no link in its path.
// Folders end with a slash.
const listFoldersScript = `cd -P -- "$1" || exit 1
if [ "$(pwd -P)" != "$1" ]; then echo "$1 is now reached through a link" >&2; exit 1; fi
ls -Ap`

// cloneNetworkEnv is the part of nairid's env a clone keeps. A sandbox such as Daytona's sets a proxy here that
// fills in the login GH_TOKEN only holds a placeholder for, and the certificate that proxy signs with.
var cloneNetworkEnv = []string{
	"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy",
	"SSL_CERT_FILE", "SSL_CERT_DIR", "GIT_SSL_CAINFO", "GIT_SSL_CAPATH", "CURL_CA_BUNDLE",
}

// newCloneCommand runs name as the agent user with no env but PATH and what every repo command gets: HOME, the
// proxy, prompts off, safe.directory and nairid's identity. So no login is in its command line.
func newCloneCommand(ctx context.Context, name string, args ...string) (*exec.Cmd, error) {
	execUser := AgentExecUser()
	if execUser == "" {
		return nil, errors.New("nairid clones a repo only as the agent user, and none is set")
	}
	return newAgentUserCommand(ctx, execUser, []string{"PATH=" + os.Getenv("PATH")}, nil, name, args...), nil
}

// cloneNetworkInput is the cloneNetworkEnv part of nairid's env as cloneScript reads it from stdin. A value
// that spans lines can't be sent that way, and no proxy or certificate path does.
func cloneNetworkInput() string {
	var input strings.Builder
	for _, key := range cloneNetworkEnv {
		if value, set := os.LookupEnv(key); set && !strings.Contains(value, "\n") {
			input.WriteString(key + "=" + value + "\n")
		}
	}
	return input.String() + "\n"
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
// gitHubLoginHelper, no login. No hook runs during the clone. The clone is stopped after RepoCloneTimeout, or
// when the disk is diskFullPercent full, and then leaves nothing.
func CloneRepoAsAgentUser(dir, tempName, name, address string, diskFullPercent int) error {
	if err := checkNamesIn(dir, tempName, name); err != nil {
		return err
	}
	// The login is the first line of the clone's stdin, so a line break in it would move the lines after it.
	login := strings.TrimRight(os.Getenv("GH_TOKEN"), "\r\n")
	if strings.ContainsAny(login, "\r\n") {
		return errors.New("refusing GH_TOKEN: it spans lines")
	}
	seconds := max(1, int((RepoCloneTimeout+time.Second-1)/time.Second))
	ctx, cancel := context.WithTimeout(context.Background(), RepoCloneTimeout+RepoCloneGrace)
	defer cancel()
	cmd, err := newCloneCommand(ctx, "sh", "-c", cloneScript, "sh", dir, tempName, name, address,
		gitHubLoginHelper, strconv.Itoa(seconds), strconv.Itoa(diskFullPercent))
	if err != nil {
		return err
	}
	cmd.Stdin = strings.NewReader(login + "\n" + cloneNetworkInput())
	output, err := runWithOutputEnd(cmd, login)
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("the clone did not end within %s", RepoCloneTimeout+RepoCloneGrace)
	}
	if err != nil {
		return fmt.Errorf("the clone failed: %w: %s", err, output)
	}
	return nil
}

// RemoveCloneLeftover removes dir/tempName, where a clone is made before it is whole, as the agent user. dir
// must have no link in its path.
func RemoveCloneLeftover(dir, tempName string) error {
	if err := checkNamesIn(dir, tempName); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), RepoLookTimeout)
	defer cancel()
	cmd, err := newCloneCommand(ctx, "sh", "-c", removeLeftoverScript, "sh", dir, tempName)
	if err != nil {
		return err
	}
	if output, err := runWithOutputEnd(cmd, ""); err != nil {
		return fmt.Errorf("failed to remove %s in %s: %w: %s", tempName, dir, err, output)
	}
	return nil
}

// runWithOutputEnd runs cmd and gives the last maxCloneOutput bytes of its output, with login masked. The
// agent user's own git config can make git print anything, its login too.
func runWithOutputEnd(cmd *exec.Cmd, login string) (string, error) {
	output := &outputEnd{keep: maxCloneOutput + len(login)}
	cmd.Stdout, cmd.Stderr = output, output
	configureFetchProcessGroup(cmd, FetchOriginWaitDelay)
	err := cmd.Run()
	return output.text(login), err
}

// outputEnd keeps the last keep bytes written to it.
type outputEnd struct {
	keep    int
	data    []byte
	dropped bool
}

func (o *outputEnd) Write(p []byte) (int, error) {
	o.data = append(o.data, p...)
	if len(o.data) > o.keep {
		o.data = append([]byte(nil), o.data[len(o.data)-o.keep:]...)
		o.dropped = true
	}
	return len(p), nil
}

// text is the end that was kept, with login masked. A login cut by the start of what was kept could show in
// part, so after a cut the first len(login) bytes go too.
func (o *outputEnd) text(login string) string {
	data := o.data
	if o.dropped {
		data = data[min(len(login), len(data)):]
	}
	text := string(data)
	if login != "" {
		text = strings.ReplaceAll(text, login, "***")
	}
	text = text[max(0, len(text)-maxCloneOutput):]
	return RedactURLCredentials(strings.TrimSpace(strings.ToValidUTF8(text, "")))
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

// TakeCloneSavedWithALogin makes dir a clone of address as nairid makes one, when dir is the top folder of a
// clone whose one origin is saved as address with a login in it, as the hosted image saves the home repo's: git
// then gets the login from gitHubLoginHelper, and the origin is saved as address. It changes nothing when the
// origin is any other address, and says whether it took the clone. The origin is saved last, so a take that fails
// leaves the address with the login, and the login settings it saved before are taken out again: the clone is
// then as it was, and not taken. A login setting the clone had values of its own for is not put back, since its
// values would have to go on a command line; the error then says so. The saved address goes into no log line, no
// error and no command line. dir must have no link in its path.
func TakeCloneSavedWithALogin(dir, address string) (bool, error) {
	top, err := cloneLookGit(dir, "rev-parse", "--show-toplevel")
	if err != nil || filepath.Clean(filepath.FromSlash(top)) != dir {
		return false, err
	}
	saved, err := cloneLookGit(dir, "config", "--get-all", "remote.origin.url")
	if err != nil || strings.Contains(saved, "\n") || !sameRepoWithALogin(saved, address) {
		return false, nil
	}
	settings := [][2]string{
		{"credential.helper", ""},
		{"credential.https://github.com.helper", gitHubLoginHelper},
		{"remote.origin.url", address},
	}
	hadOwnValues := map[string]bool{}
	for _, setting := range settings[:2] {
		own, err := hasOwnValues(dir, setting[0])
		if err != nil {
			return false, fmt.Errorf("failed to read %s in the clone of %s: %w", setting[0], address, err)
		}
		hadOwnValues[setting[0]] = own
	}
	for i, setting := range settings {
		if _, err := cloneLookGit(dir, "config", "--replace-all", setting[0], setting[1]); err != nil {
			if setting[0] == "remote.origin.url" && originIs(dir, address) {
				return true, nil
			}
			err = fmt.Errorf("failed to save %s in the clone of %s: %w", setting[0], address, err)
			return false, errors.Join(err, takeOutLoginSettings(dir, settings[:i+1], hadOwnValues))
		}
	}
	return true, nil
}

// hasOwnValues says whether key has a value in the clone's own config.
func hasOwnValues(dir, key string) (bool, error) {
	_, err := cloneLookGit(dir, "config", "--local", "--get-all", key)
	if exitCodeOf(err) == 1 {
		return false, nil
	}
	return err == nil, err
}

func originIs(dir, address string) bool {
	origin, err := cloneLookGit(dir, "config", "--get-all", "remote.origin.url")
	return err == nil && origin == address
}

// takeOutLoginSettings takes the login settings among settings out of the clone's config again. The origin is
// never among those: its old value holds the login.
func takeOutLoginSettings(dir string, settings [][2]string, hadOwnValues map[string]bool) error {
	var errs []error
	for _, setting := range settings {
		key := setting[0]
		switch {
		case key == "remote.origin.url":
		case hadOwnValues[key]:
			errs = append(errs, fmt.Errorf("%s had values of the clone's own, which may stay replaced", key))
		default:
			if _, err := cloneLookGit(dir, "config", "--unset-all", key); err != nil && exitCodeOf(err) != 5 {
				errs = append(errs, fmt.Errorf("failed to take %s out again: %w", key, err))
			}
		}
	}
	return errors.Join(errs...)
}

func exitCodeOf(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

// sameRepoWithALogin says whether saved is address with a login added: the same scheme, host and path, the host
// and the path in any case, the path with or without .git at its end, and nothing else in it.
func sameRepoWithALogin(saved, address string) bool {
	savedURL, err := url.Parse(saved)
	if err != nil || savedURL.User == nil {
		return false
	}
	want, err := url.Parse(address)
	if err != nil || want.User != nil {
		return false
	}
	repoPath := func(u *url.URL) string { return strings.ToLower(strings.TrimSuffix(u.Path, ".git")) }
	return strings.EqualFold(savedURL.Scheme, want.Scheme) && strings.EqualFold(savedURL.Host, want.Host) &&
		repoPath(savedURL) == repoPath(want) && savedURL.Opaque == "" && savedURL.RawPath == "" &&
		savedURL.RawQuery == "" && !savedURL.ForceQuery && savedURL.Fragment == ""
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
