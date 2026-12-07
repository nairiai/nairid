package clients

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"nairid/core/log"
)

// agentHomesDir is a var so tests can stand in for /home.
var agentHomesDir = "/home"

// SetAgentHomesDirForTest stands dir in for /home, for tests in other packages, and returns a function that
// puts /home back.
func SetAgentHomesDirForTest(dir string) (restore func()) {
	original := agentHomesDir
	agentHomesDir = dir
	return func() { agentHomesDir = original }
}

// newRepoCommand builds a command that runs in the repo or a job worktree (git, gh, cat).
// The agent can write there, hooks and config included, so in managed mode the command runs
// as the agent user with the agent's env, never as nairid's user.
func newRepoCommand(name string, args ...string) *exec.Cmd {
	return newRepoCommandContext(context.Background(), nil, name, args...)
}

func newRepoCommandContext(ctx context.Context, extraEnv []string, name string, args ...string) *exec.Cmd {
	execUser := AgentExecUser()
	if execUser == "" {
		cmd := exec.CommandContext(ctx, name, args...)
		if len(extraEnv) > 0 {
			cmd.Env = append(os.Environ(), extraEnv...)
		}
		return cmd
	}
	return newAgentUserCommand(ctx, execUser, os.Environ(), extraEnv, name, args...)
}

// newAgentUserCommand runs name as execUser with environ, cleaned for the agent, as its env. The env goes into
// the command line, so every process list shows it.
func newAgentUserCommand(
	ctx context.Context, execUser string, environ, extraEnv []string, name string, args ...string,
) *exec.Cmd {
	// The GitHub token here can be a placeholder that only the secret proxy fills in.
	env := InjectProxyEnv(UpdateHomeForUser(FilterEnvForAgent(environ), execUser))
	env = append(env, managedGitEnv()...)
	env = append(env, extraEnv...)
	quoted := make([]string, 0, len(env))
	for _, entry := range env {
		quoted = append(quoted, shellQuote(entry))
	}
	script := "umask 002 && exec env -i " + strings.Join(quoted, " ") + " " + buildShellCommand(name, args)
	return exec.CommandContext(ctx, "sudo", "-n", "-u", execUser, "bash", "-c", script)
}

// managedGitEnv: sudo can give git a fresh tty, so prompts are off or a bad token would hang the turn.
func managedGitEnv() []string {
	return append([]string{"GIT_TERMINAL_PROMPT=0"}, managedGitConfigEnv(0)...)
}

// managedGitConfigEnv passes config at command scope, which beats the repo's own config: git reads
// safe.directory only from protected config, and the repo is still owned by nairid's user. Commits
// keep nairid's identity. The entries start at index first, after the ones the env already holds.
func managedGitConfigEnv(first int) []string {
	pairs := [][2]string{{"safe.directory", "*"}}
	name, email := daemonGitIdentity()
	if name != "" {
		pairs = append(pairs, [2]string{"user.name", name})
	}
	if email != "" {
		pairs = append(pairs, [2]string{"user.email", email})
	}
	env := []string{fmt.Sprintf("GIT_CONFIG_COUNT=%d", first+len(pairs))}
	for i, pair := range pairs {
		env = append(env,
			fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", first+i, pair[0]),
			fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", first+i, pair[1]),
		)
	}
	return env
}

// completeGitConfigCount is the GIT_CONFIG_COUNT that env holds when every entry it counts is there.
// Otherwise it is 0, so nairid's entries replace a set that git would reject on every command.
func completeGitConfigCount(env []string) int {
	vars := make(map[string]string, len(env))
	for _, entry := range env {
		if name, value, ok := strings.Cut(entry, "="); ok {
			vars[name] = value
		}
	}
	count, err := strconv.Atoi(vars["GIT_CONFIG_COUNT"])
	if err != nil || count < 0 {
		return 0
	}
	for i := range count {
		_, hasValue := vars[fmt.Sprintf("GIT_CONFIG_VALUE_%d", i)]
		if vars[fmt.Sprintf("GIT_CONFIG_KEY_%d", i)] == "" || !hasValue {
			return 0
		}
	}
	return count
}

// daemonGitIdentity reads nairid's own global identity. It runs from / so no repo config is
// involved, and `config --get` runs no hooks or helpers. A var so tests can stub it.
var daemonGitIdentity = sync.OnceValues(func() (string, string) {
	get := func(key string) string {
		cmd := exec.Command("git", "config", "--global", "--get", key)
		cmd.Dir = "/"
		out, err := cmd.Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	return get("user.name"), get("user.email")
})

// rebuildCommand copies a finished command for a retry. Args carries the sudo wrapper.
func rebuildCommand(cmd *exec.Cmd) *exec.Cmd {
	next := exec.Command(cmd.Args[0], cmd.Args[1:]...)
	next.Dir = cmd.Dir
	next.Env = cmd.Env
	return next
}

// readRepoFile reads a file from an agent-writable tree as the agent user, so a link the agent
// planted can't make nairid read one of its own files. An empty dir means the working directory.
func readRepoFile(dir, path string) ([]byte, error) {
	if AgentExecUser() == "" {
		return os.ReadFile(filepath.Join(dir, path))
	}
	cmd := newRepoCommand("cat", "--", path)
	cmd.Dir = dir
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return stdout.Bytes(), nil
}

// ReadRepoFile is readRepoFile for other packages.
func ReadRepoFile(dir, path string) ([]byte, error) {
	return readRepoFile(dir, path)
}

// MakeRepoDir creates a folder in an agent-writable tree as the agent user, the way readRepoFile reads.
// A folder that is already there is fine.
func MakeRepoDir(path string) error {
	if AgentExecUser() == "" {
		if err := os.Mkdir(path, 0o777); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		return nil
	}
	if output, err := newRepoCommand("mkdir", "-p", "--", path).CombinedOutput(); err != nil {
		return fmt.Errorf("mkdir %s: %w\nOutput: %s", path, err, string(output))
	}
	return nil
}

// MakeNewRepoDir creates a folder in an agent-writable tree as MakeRepoDir does, but fails when anything is at
// path already, so the folder it makes is new.
func MakeNewRepoDir(path string) error {
	if AgentExecUser() == "" {
		return os.Mkdir(path, 0o777)
	}
	if output, err := newRepoCommand("mkdir", "--", path).CombinedOutput(); err != nil {
		return fmt.Errorf("mkdir %s: %w\nOutput: %s", path, err, string(output))
	}
	return nil
}

// RemoveRepoFile removes a file in an agent-writable tree as the agent user. A file that is gone is fine.
func RemoveRepoFile(path string) error {
	if AgentExecUser() == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if output, err := newRepoCommand("rm", "-f", "--", path).CombinedOutput(); err != nil {
		return fmt.Errorf("rm %s: %w\nOutput: %s", path, err, string(output))
	}
	return nil
}

// removeDirInScript: $1 is a folder with no link in its path, $2 one name in it. cd -P and pwd -P refuse $1
// when a link was put on its path since, and rm never follows a link.
const removeDirInScript = `cd -P -- "$1" || exit 1
if [ "$(pwd -P)" != "$1" ]; then echo "$1 is now reached through a link" >&2; exit 1; fi
rm -rf -- "./$2"`

// RemoveRepoDirIn removes the entry name in dir and all in it, as the agent user, the way RemoveRepoFile
// removes a file. dir must have no link in its path. Nothing outside dir is removed.
func RemoveRepoDirIn(dir, name string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return fmt.Errorf("refusing to remove in %q: not a clean absolute folder", dir)
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("refusing to remove %q: not one name in %s", name, dir)
	}
	if output, err := newRepoCommand("sh", "-c", removeDirInScript, "sh", dir, name).CombinedOutput(); err != nil {
		return fmt.Errorf("remove %s in %s: %w\nOutput: %s", name, dir, err, string(output))
	}
	return nil
}

// EnsureWorktreeBaseDir creates the directory job worktrees go in. In managed mode the agent user
// adds worktrees there, so it must be group-writable, and older versions created it 0755. os.Root
// keeps a link the agent planted from pointing the chmod outside the agent's home.
func EnsureWorktreeBaseDir(dir string) error {
	execUser := AgentExecUser()
	if execUser == "" {
		return os.MkdirAll(dir, 0755)
	}
	home := filepath.Join(agentHomesDir, execUser)
	rel, err := filepath.Rel(home, dir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return fmt.Errorf("worktree base %s is not inside %s", dir, home)
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := root.MkdirAll(rel, 0775); err != nil {
		return err
	}
	for p := rel; p != "."; p = filepath.Dir(p) {
		info, err := root.Stat(p)
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0o070 == 0o070 {
			continue
		}
		// Keeps setgid so new worktrees stay in the daemon's group.
		mode := info.Mode()&(fs.ModePerm|fs.ModeSetgid) | 0o070
		// Fails only for a dir nairid doesn't own; git reports it if the agent can't write there.
		if err := root.Chmod(p, mode); err != nil {
			log.Warn("⚠️ Could not make %s group-writable: %v", filepath.Join(home, p), err)
		}
	}
	return nil
}
