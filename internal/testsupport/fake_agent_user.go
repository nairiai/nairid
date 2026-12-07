package testsupport

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// FakeAgentUser lets the commands nairid runs as the agent user run here. Its sudo drops "-n -u <user>" and
// records each call. Its git records each call, the HOME it runs with and its GH_TOKEN, then runs the real
// git with no system config, no automatic maintenance, the file transport only, and
// https://github.com/<owner>/<repo>.git read from MakeRemote's bare repos, so nothing leaves this machine. Its
// df shows a disk 50% full, or as set.
type FakeAgentUser struct {
	dir     string
	remotes string
	realGit string
}

// InstallFakeAgentUser puts the fake sudo and git first on PATH. gitConfig entries, as in key=value, go to
// every git call as -c, the way the agent user's own config would.
func InstallFakeAgentUser(t *testing.T, gitConfig ...string) *FakeAgentUser {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	f := &FakeAgentUser{dir: t.TempDir(), remotes: t.TempDir(), realGit: realGit}
	bin := filepath.Join(f.dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	sudo := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + quote(f.record("sudo")) + "\n" +
		"[ \"$1\" = -n ] && shift\n[ \"$1\" = -u ] || exit 97\nshift 2\nexec \"$@\"\n"
	configArgs := []string{
		"-c", "maintenance.auto=false",
		"-c", quote("url.file://" + f.remotes + "/.insteadOf=https://github.com/"),
	}
	for _, entry := range gitConfig {
		configArgs = append(configArgs, "-c", quote(entry))
	}
	git := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + quote(f.record("git-args")) + "\n" +
		"printf 'HOME=%s GH_TOKEN=%s\\n' \"$HOME\" \"${GH_TOKEN-unset}\" >> " + quote(f.record("git-env")) + "\n" +
		"GIT_CONFIG_NOSYSTEM=1 GIT_ALLOW_PROTOCOL=file exec " + quote(realGit) + " " + strings.Join(configArgs, " ") +
		" \"$@\"\n"
	realDf, err := exec.LookPath("df")
	if err != nil {
		t.Fatal(err)
	}
	df := "#!/bin/sh\nif [ -f " + quote(f.record("disk")) + " ]; then used=$(cat " + quote(f.record("disk")) +
		"); printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\\n/dev/fake 100 %s %s %s%% /\\n' " +
		"\"$used\" $((100 - used)) \"$used\"; else exec " + quote(realDf) + " \"$@\"; fi\n"
	if err := os.WriteFile(f.record("disk"), []byte("50"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{"sudo": sudo, "git": git, "df": df} {
		WriteScript(t, filepath.Join(bin, name), script)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return f
}

// MakeRemote makes the bare repo that https://github.com/<name>.git reads from, with one commit on main.
func (f *FakeAgentUser) MakeRemote(t *testing.T, name string) string {
	t.Helper()
	remote := filepath.Join(f.remotes, name+".git")
	work := t.TempDir()
	f.Git(t, f.remotes, "init", "-q", "--bare", "-b", "main", remote)
	f.Git(t, work, "init", "-q", "-b", "main")
	f.Git(t, work, "commit", "-q", "--allow-empty", "-m", "base")
	f.Git(t, work, "push", "-q", remote, "main")
	return remote
}

// Git runs the real git in dir, with no user or system config, and fails the test if git fails.
func (f *FakeAgentUser) Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(f.realGit, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_ALLOW_PROTOCOL=file", "GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *FakeAgentUser) record(name string) string {
	return filepath.Join(f.dir, name+".log")
}

func (f *FakeAgentUser) lines(name string) []string {
	data, err := os.ReadFile(f.record(name))
	if err != nil || len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// SudoCalls is every command line sudo was given, as one text.
func (f *FakeAgentUser) SudoCalls() string {
	data, _ := os.ReadFile(f.record("sudo"))
	return string(data)
}

// GitArgs are the arguments of each git call.
func (f *FakeAgentUser) GitArgs() []string { return f.lines("git-args") }

// GitEnv is "HOME=<home> GH_TOKEN=<value, or unset>" for each git call, in the order of GitArgs.
func (f *FakeAgentUser) GitEnv() []string { return f.lines("git-env") }

// SetDiskUsedPercent sets how full df shows the disk.
func (f *FakeAgentUser) SetDiskUsedPercent(t *testing.T, percent int) {
	t.Helper()
	if err := os.WriteFile(f.record("disk"), []byte(strconv.Itoa(percent)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// DiskFile is the file that holds how full df shows the disk, for a fake command to change.
func (f *FakeAgentUser) DiskFile() string { return f.record("disk") }

// UseRealDisk has df show the real disk.
func (f *FakeAgentUser) UseRealDisk(t *testing.T) {
	t.Helper()
	if err := os.Remove(f.record("disk")); err != nil {
		t.Fatal(err)
	}
}

// PutFirstOnPath puts an executable called name with script first on PATH, before the fake ones.
func PutFirstOnPath(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	WriteScript(t, filepath.Join(dir, name), script)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// GitPath is the fake git, for a wrapper put before it on PATH.
func (f *FakeAgentUser) GitPath() string { return filepath.Join(f.dir, "bin", "git") }

// FilesHolding lists the files under dir whose content holds text. A file removed between the listing of its
// folder and its read, as git's lock files are, holds nothing.
func FilesHolding(t *testing.T, dir, text string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err == nil && strings.Contains(string(data), text) {
			found = append(found, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
