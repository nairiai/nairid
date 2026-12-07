package testsupport

import (
	"cmp"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// isolatedGitEnv runs git with no user or system config, no automatic maintenance and the tests' identity.
var isolatedGitEnv = []string{
	"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
	"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=maintenance.auto", "GIT_CONFIG_VALUE_0=false",
	"GIT_AUTHOR_NAME=test", "GIT_COMMITTER_NAME=test",
	"GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_EMAIL=test@example.com",
}

var repoOnBareRemoteTemplate struct {
	once sync.Once
	dir  string
	err  error
}

// RepoOnBareRemote fills the empty folders remote and repo as these commands do, run with no user or system
// config and no automatic maintenance: remote is a bare repo whose main holds one empty commit, and repo is on
// main and tracks origin/main. A push reaches remote with none of the pusher's config, so remote keeps its own.
//
//	git -C <remote> init -q --bare -b main
//	git -C <remote> config maintenance.auto false
//	git -C <repo> init -q -b main
//	git -C <repo> commit -q --allow-empty -m base
//	git -C <repo> remote add origin <remote>
//	git -C <repo> push -q -u origin main
//
// Under Main the pair is made once per test binary, with the git found before any test ran, and copied; then
// repo's origin is set to remote.
func RepoOnBareRemote(t testing.TB, remote, repo string) {
	t.Helper()
	if sharedDir == "" {
		if err := makeRepoOnBareRemote(remote, repo); err != nil {
			t.Fatal(err)
		}
		return
	}
	template := &repoOnBareRemoteTemplate
	template.once.Do(func() {
		template.dir = filepath.Join(sharedDir, "repo-on-bare-remote")
		template.err = makeRepoOnBareRemote(filepath.Join(template.dir, "remote"), filepath.Join(template.dir, "repo"))
	})
	if template.err != nil {
		t.Fatal(template.err)
	}
	if err := os.CopyFS(remote, os.DirFS(filepath.Join(template.dir, "remote"))); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(repo, os.DirFS(filepath.Join(template.dir, "repo"))); err != nil {
		t.Fatal(err)
	}
	if err := isolatedGit(repo, "remote", "set-url", "origin", remote); err != nil {
		t.Fatal(err)
	}
}

func makeRepoOnBareRemote(remote, repo string) error {
	for _, dir := range []string{remote, repo} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	for _, step := range []struct {
		dir  string
		args []string
	}{
		{remote, []string{"init", "-q", "--bare", "-b", "main"}},
		{remote, []string{"config", "maintenance.auto", "false"}},
		{repo, []string{"init", "-q", "-b", "main"}},
		{repo, []string{"commit", "-q", "--allow-empty", "-m", "base"}},
		{repo, []string{"remote", "add", "origin", remote}},
		{repo, []string{"push", "-q", "-u", "origin", "main"}},
	} {
		if err := isolatedGit(step.dir, step.args...); err != nil {
			return err
		}
	}
	return nil
}

func isolatedGit(dir string, args ...string) error {
	cmd := exec.Command(cmp.Or(gitPath, "git"), args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), isolatedGitEnv...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %v in %s: %w\n%s", args, dir, err, out)
	}
	return nil
}
